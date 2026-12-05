package controller

import (
	"encoding/json"
	"net/http"
	"time"

	"hostlier/internal/model"
	"hostlier/internal/sshidentity"
)

const sshSudoSweepInterval = 30 * time.Second

// apiSSHAccess admits only independently approved public-key enrollment, sudo elevation or revocation.
func (c *Controller) apiSSHAccess(r *http.Request, actor string) (any, error) {
	if err := c.maintenanceAdministrator(actor); err != nil {
		return nil, err
	}
	if actor == "local" {
		return nil, model.Err("SSH_IDENTITY", "SSH enrollment requires a named owner device")
	}
	if c.opts.SSHAccess == nil {
		return nil, model.Err("MAINTENANCE_UNAVAILABLE", "Upgrade the controller for managed SSH access")
	}
	if r.URL.Path == "/v1/controller/ssh/sudo" {
		if r.Method != "DELETE" {
			return endpointNotFound()
		}
		if err := emptyBody(r); err != nil {
			return nil, err
		}
		cleaner, ok := c.opts.SSHAccess.(model.ControllerSSHSudoCleaner)
		if !ok {
			return nil, model.Err("MAINTENANCE_UNAVAILABLE", "Upgrade the controller for managed SSH sudo management")
		}
		if err := cleaner.RevokeSudo(r.Context(), actor); err != nil {
			return nil, err
		}
		return map[string]bool{"sudoRevoked": true}, nil
	}
	// Dispatch only the explicitly supported SSH operations.
	switch r.Method {
	// Keep this operation within the validated SSH contract.
	case "POST":
		var input model.SSHAccessRequest
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		if _, err := input.SudoDuration(); err != nil {
			return nil, err
		}
		return c.opts.SSHAccess.Grant(r.Context(), actor, input)
	// Keep this operation within the validated SSH contract.
	case "DELETE":
		if err := emptyBody(r); err != nil {
			return nil, err
		}
		if err := c.opts.SSHAccess.Revoke(r.Context(), actor); err != nil {
			return nil, err
		}
		return map[string]bool{"revoked": true}, nil
	}
	return endpointNotFound()
}

// sshAccessReview binds account provisioning to an exact device, public key and OS privilege boundary.
func (c *Controller) sshAccessReview(request humanRequest, actor string, review map[string]any) (json.RawMessage, error) {
	if err := c.maintenanceAdministrator(actor); err != nil {
		return nil, err
	}
	if c.opts.SSHAccess == nil {
		return nil, model.Err("MAINTENANCE_UNAVAILABLE", "Upgrade the controller for managed SSH access")
	}
	review["linuxUser"] = sshidentity.UserName(actor)
	if request.Path == "/v1/controller/ssh/sudo" {
		if request.Method != "DELETE" {
			return nil, model.Err("INVALID_REQUEST", "Unsupported SSH sudo action")
		}
		review["privileges"] = "Revoke temporary sudo (root) elevation for this managed Linux shell while keeping unprivileged SSH access active."
		return json.Marshal(review)
	}
	review["privileges"] = "Unprivileged Linux shell; no sudo, Docker group, agent forwarding or port forwarding. SSH access persists until explicitly revoked."
	if request.Method == "POST" {
		var input model.SSHAccessRequest
		if json.Unmarshal(request.Body, &input) != nil {
			return nil, model.Err("INVALID_REQUEST", "Invalid SSH public key request")
		}
		_, fingerprint, err := sshidentity.PublicKey(input.PublicKey)
		if err != nil {
			return nil, err
		}
		review["publicKeyFingerprint"] = fingerprint
		duration, err := input.SudoDuration()
		if err != nil {
			return nil, err
		}
		if input.Sudo {
			review["sudo"] = true
			review["sudoDuration"] = duration.String()
			review["privileges"] = "Privileged Linux shell with temporary passwordless sudo (root) for " + duration.String() + "; no agent forwarding or port forwarding. Sudo expires automatically; SSH access persists until explicitly revoked."
		}
		// Keep this value scoped to the SSH access contract.
	} else if request.Method != "DELETE" {
		return nil, model.Err("INVALID_REQUEST", "Unsupported SSH access action")
	}
	return json.Marshal(review)
}

// startSSHSudoSweeper periodically removes expired managed SSH sudoers drop-ins.
func (c *Controller) startSSHSudoSweeper() {
	cleaner, ok := c.opts.SSHAccess.(model.ControllerSSHSudoCleaner)
	if !ok {
		return
	}
	c.sweepExpiredSSHSudo(cleaner)
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ticker := time.NewTicker(sshSudoSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-ticker.C:
				c.sweepExpiredSSHSudo(cleaner)
			}
		}
	}()
}

// sweepExpiredSSHSudo runs disk cleanup outside the controller lock and acquires c.mu only to log errors.
func (c *Controller) sweepExpiredSSHSudo(cleaner model.ControllerSSHSudoCleaner) {
	if err := cleaner.SweepExpiredSudo(c.ctx, c.opts.Now()); err != nil {
		c.mu.Lock()
		if !c.closed {
			c.log("SSH sudo expiry sweep error: "+err.Error(), "", "warn")
		}
		c.mu.Unlock()
	}
}
