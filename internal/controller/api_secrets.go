package controller

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"hostlier/internal/model"
	"hostlier/internal/store"
)

var secretOwnerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// apiSecrets routes authenticated requests for encrypted secret revision management.
func (c *Controller) apiSecrets(r *http.Request, p []string, actor string) (any, error) {
	method := r.Method

	// Return names and current revision identities without encrypted payloads.
	if method == "GET" && len(p) == 2 {
		return c.listSecrets(r)
	}
	// Reject paths that do not name exactly one secret.
	if len(p) != 3 {
		return endpointNotFound()
	}
	name := p[2]
	// Reject this path: Invalid secret name.
	if strings.ContainsAny(name, "/\\") || required(name) != nil {
		return nil, model.Err("INVALID_SECRET", "Invalid secret name")
	}
	// Route uploads through encrypted, idempotent revision creation.
	if method == "PUT" {
		return c.putSecret(r, name, actor)
	}
	// Validate retained references before secret deletion.
	if method == "DELETE" {
		return c.deleteSecret(r, name)
	}

	return endpointNotFound()
}

// listSecrets returns secret metadata, optionally filtered to one swarm without disclosing values.
func (c *Controller) listSecrets(r *http.Request) (any, error) {
	filterSwarm := ""
	// Resolve an explicit swarm filter before reading persisted secret metadata.
	if raw := strings.TrimSpace(r.URL.Query().Get("swarm")); raw != "" {
		group, err := c.swarm(raw)
		if err != nil {
			return nil, err
		}
		filterSwarm = group.ID
	}
	items, err := c.store.Collection(r.Context(), "secrets", store.CollectionQuery{})
	// Propagate storage failures instead of returning an incomplete inventory.
	if err != nil {
		return nil, err
	}
	values := []any{}
	// Project each secret's non-sensitive metadata and optional swarm scope.
	for _, item := range items {
		var secret Secret
		if err := json.Unmarshal(item.Payload, &secret); err != nil {
			return nil, err
		}
		if filterSwarm != "" && secret.SwarmID != filterSwarm {
			continue
		}
		values = append(values, c.secretListEntry(item.Key, secret))
	}
	return map[string]any{"secrets": values}, nil
}

// secretListEntry formats one secret's safe public metadata row.
func (c *Controller) secretListEntry(name string, secret Secret) map[string]string {
	entry := map[string]string{"name": name, "revision": secret.Current}
	if secret.Owner != "" {
		entry["owner"] = secret.Owner
	}
	if secret.SwarmID != "" {
		entry["swarm"] = c.swarmDisplayName(secret.SwarmID)
	}
	return entry
}

// swarmDisplayName returns the human-readable swarm name for an immutable swarm ID.
func (c *Controller) swarmDisplayName(id string) string {
	if group, ok := c.state.Swarms[id]; ok {
		return group.Name
	}
	return id
}

// resolveSecretScope validates mutually exclusive app-owner and swarm scope fields.
func (c *Controller) resolveSecretScope(name string, b secretWriteRequest) (string, string, error) {
	if err := validateSecretOwnerField(b); err != nil {
		return "", "", err
	}
	swarmID, swarmName, err := c.resolveSecretSwarm(b.Swarm)
	if err != nil {
		return "", "", err
	}
	if existing := c.state.Secrets[name]; existing != nil && (existing.Owner != b.Owner || existing.SwarmID != swarmID) {
		return "", "", model.Err("SECRET_OWNER", "Secret ownership or swarm scope cannot be changed")
	}
	return swarmID, swarmName, nil
}

func validateSecretOwnerField(b secretWriteRequest) error {
	if b.Owner != "" && b.Swarm != "" {
		return model.Err("INVALID_SECRET", "Choose either owner or swarm for a secret, not both")
	}
	if b.Owner != "" && (!secretOwnerName.MatchString(b.Owner) || strings.HasSuffix(b.Owner, "-")) {
		return model.Err("INVALID_SECRET", "Invalid owning application name")
	}
	return nil
}

func (c *Controller) resolveSecretSwarm(selector string) (string, string, error) {
	if selector == "" {
		return "", "", nil
	}
	group, err := c.swarm(selector)
	if err != nil {
		return "", "", err
	}
	return group.ID, group.Name, nil
}

// putSecret encrypts secret revisions and preserves durable idempotent upload replay.
func (c *Controller) putSecret(r *http.Request, name, actor string) (any, error) {
	var b secretWriteRequest
	// Reject malformed JSON and unrecognized request fields before using caller input.
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	// Reject this path: Secret must contain 1–65536 bytes.
	if len(b.Value) == 0 || len(b.Value) > 65536 {
		return nil, model.Err("INVALID_SECRET", "Secret must contain 1–65536 bytes")
	}
	swarmID, swarmName, err := c.resolveSecretScope(name, b)
	// Reject invalid or conflicting app/swarm scopes before checking writes.
	if err != nil {
		return nil, err
	}
	// Require a nonempty bounded identity before continuing.
	if err := required(b.RequestID); err != nil {
		return nil, err
	}
	return c.commitSecretWrite(name, actor, swarmID, swarmName, b)
}

// commitSecretWrite deduplicates writes and stores encrypted secret revisions.
func (c *Controller) commitSecretWrite(name, actor, swarmID, swarmName string, b secretWriteRequest) (any, error) {
	key := verifier(actor + "|" + b.RequestID)
	signature := c.store.Authenticate(name + "|" + b.Value)
	// Replay an existing upload only when its keyed request signature matches.
	if prior, ok := c.state.Writes[key]; ok {
		if prior.Signature != signature {
			return nil, model.Err("IDEMPOTENCY_CONFLICT", "Request ID already used")
		}
		return secretWriteReply(prior.Name, prior.Revision, swarmName), nil
	}
	revision, err := c.unchangedSecretRevision(name, b.Value)
	if err != nil {
		return nil, err
	}
	// Repeated declarative deployments reuse the current encrypted revision.
	if revision != "" {
		c.state.Writes[key] = Write{signature, name, revision}
		return secretWriteReply(name, revision, swarmName), nil
	}
	ciphertext, err := c.store.Encrypt(b.Value)
	if err != nil {
		return nil, err
	}
	revision = random()
	c.retainSecretRevision(name, revision, ciphertext)
	c.state.Secrets[name].Owner = b.Owner
	c.state.Secrets[name].SwarmID = swarmID
	c.state.Writes[key] = Write{signature, name, revision}
	c.state.Generation++
	c.log("Secret revision stored", "", "info")
	return secretWriteReply(name, revision, swarmName), nil
}

// secretWriteReply formats the secret upload response with optional swarm metadata.
func secretWriteReply(name, revision, swarmName string) map[string]string {
	reply := map[string]string{"name": name, "revision": revision}
	if swarmName != "" {
		reply["swarm"] = swarmName
	}
	return reply
}

// deleteSecret retains secrets referenced by rollback history or active operations.
func (c *Controller) deleteSecret(r *http.Request, name string) (any, error) {
	// Preserve package credentials required by accepted or retained workflow resources.
	if err := c.workflowSecretReference(name); err != nil {
		return nil, err
	}
	// Reject unexpected payload fields on this bodyless action.
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	// Keep secret revisions required by retained rollback history.
	if err := c.retainedSecretReference(name); err != nil {
		return nil, err
	}
	// Keep secret revisions required by accepted operations.
	if err := c.activeSecretReference(name); err != nil {
		return nil, err
	}
	c.deleteSecretState(name)
	c.state.Generation++
	return map[string]any{"deleted": true}, nil
}

// deleteSecretState removes encrypted revisions and stale upload receipts.
// Callers perform reference and ownership checks before invoking it.
func (c *Controller) deleteSecretState(name string) {
	delete(c.state.Secrets, name)
	for id, write := range c.state.Writes {
		if write.Name == name {
			delete(c.state.Writes, id)
		}
	}
}

// retainedSecretReference protects secret revisions needed by retained deployments.
func (c *Controller) retainedSecretReference(name string) error {
	// Include every retained application when enforcing the shared state invariant.
	for _, a := range c.state.Applications {
		// The active revision may not be duplicated in rollback history.
		for _, ref := range a.SecretRefs {
			if ref.Name == name {
				return model.Err("SECRET_IN_USE", "Secret is referenced by active deployment")
			}
		}
		// Inspect retained revisions because rollback still depends on their immutable inputs.
		for _, revision := range a.Revisions {
			// Check every retained secret revision so older credentials remain protected.
			for _, ref := range revision.SecretRefs {
				// Reject this path: Secret is referenced by retained deployment.
				if ref.Name == name {
					return model.Err("SECRET_IN_USE", "Secret is referenced by retained deployment")
				}
			}
		}
	}

	return nil
}

// activeSecretReference protects secret revisions needed by accepted unfinished operations.
func (c *Controller) activeSecretReference(name string) error {
	// Inspect accepted operations as well as active state before allowing conflicting work.
	for _, op := range c.state.Operations {
		// Protect references held by accepted work that has not finished.
		if op.Status == "queued" || op.Status == "running" {
			// Check every retained secret revision so older credentials remain protected.
			for _, ref := range op.SecretRefs {
				// Reject this path: Secret referenced by active operation.
				if ref.Name == name {
					return model.Err("SECRET_IN_USE", "Secret referenced by active operation")
				}
			}
		}
	}

	return nil
}

// secretWriteRequest bounds the recognized JSON fields for this API action.
type secretWriteRequest struct {
	Value     string `json:"value"`
	RequestID string `json:"requestId"`
	Owner     string `json:"owner,omitempty"`
	Swarm     string `json:"swarm,omitempty"`
}
