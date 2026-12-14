package resources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hostlier/internal/model"
	"regexp"
	"strings"
)

const postgresEvidenceSQL = `SELECT n.nspname||'.'||c.relname, query_to_xml(format('SELECT count(*),md5(coalesce(string_agg(row_to_json(t)::text,E''\n'' ORDER BY row_to_json(t)::text),'''')) FROM %I.%I t',n.nspname,c.relname),false,true,'') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','m') AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%' ORDER BY 1;
SELECT table_schema,table_name,column_name,data_type,is_nullable,column_default FROM information_schema.columns WHERE table_schema NOT IN ('pg_catalog','information_schema') ORDER BY table_schema,table_name,ordinal_position;
SELECT n.nspname,c.relname,query_to_xml(format('SELECT last_value,is_called FROM %I.%I',n.nspname,c.relname),false,true,'') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='S' ORDER BY 1,2;`

const redisEvidenceScript = `local out={} for db=0,15 do redis.call('SELECT',db) local keys=redis.call('KEYS','*') table.sort(keys) for _,k in ipairs(keys) do local typ=redis.call('TYPE',k).ok local v={} if typ=='string' then v={redis.call('GET',k)} elseif typ=='list' then v=redis.call('LRANGE',k,0,-1) elseif typ=='set' then v=redis.call('SMEMBERS',k) table.sort(v) elseif typ=='zset' then v=redis.call('ZRANGE',k,0,-1,'WITHSCORES') elseif typ=='hash' then local fields=redis.call('HKEYS',k) table.sort(fields) for _,f in ipairs(fields) do table.insert(v,f) table.insert(v,redis.call('HGET',k,f)) end else return redis.error_reply('Hostlier verification does not support '..typ) end table.insert(out,{key=tostring(db)..':'..redis.sha1hex(k),hash=redis.sha1hex(typ..cjson.encode(v)),expires=redis.call('PEXPIRETIME',k)}) if #out>100000 then return redis.error_reply('Hostlier verification key limit') end end end if #out==0 then return '[]' end return cjson.encode(out)`

// evidenceCommands use authenticated native queries rather than treating container readiness as data recovery.
func evidenceCommands(engine string, c model.ResourceCredentials) ([]string, []string) {
	// Select the explicit recovery operation or native engine behavior.
	switch engine {
	case "postgres":
		base := []string{"psql", "-h", "127.0.0.1", "-U", c.Username, "-d", c.Database, "-v", "ON_ERROR_STOP=1", "-Atc"}
		return append(append([]string{}, base...), "SHOW server_version"), append(base, postgresEvidenceSQL)
	case "redis":
		return []string{"redis-cli", "--raw", "--user", c.Username, "INFO", "server"}, []string{"redis-cli", "--raw", "--user", c.Username, "EVAL", redisEvidenceScript, "0"}
	case "neo4j":
		base := []string{"cypher-shell", "-a", "bolt://localhost:7687", "-u", c.Username, "--format", "plain"}
		return []string{"neo4j", "--version"}, append(base, "CALL db.awaitIndexes(120); MATCH(n) RETURN id(n),labels(n),properties(n) ORDER BY id(n); MATCH(a)-[r]->(b) RETURN id(r),id(a),id(b),type(r),properties(r) ORDER BY id(r); SHOW CONSTRAINTS YIELD name,type,entityType,labelsOrTypes,properties RETURN name,type,entityType,labelsOrTypes,properties ORDER BY name;")
	}
	return nil, nil
}

// decodeEvidence retains only hashes and the observed native version in public recovery state.
func decodeEvidence(engine string, version, data []byte) (model.DatabaseEvidence, error) {
	out := model.DatabaseEvidence{Engine: engine}
	pattern := regexp.MustCompile(`[0-9]+\.[0-9]+(?:\.[0-9]+)?`)
	out.Version = pattern.FindString(string(version))
	// Empty or malformed results cannot pass a restore check.
	if out.Version == "" {
		return out, model.Err("RECOVERY_VERIFY", "Native verification returned no version or content")
	}
	sum := sha256.Sum256(data)
	out.Digest = hex.EncodeToString(sum[:])
	// Redis expiration uses absolute timestamps so verification can distinguish expiry from loss.
	if engine == "redis" {
		// Reject this request: Redis native verification failed or found unsupported data types.
		if json.Unmarshal(data, &out.Items) != nil {
			return out, model.Err("RECOVERY_VERIFY", "Redis native verification failed or found unsupported data types")
		}
	}
	return out, nil
}

func validateEvidenceCredentials(c model.ResourceCredentials) error {
	safeIdent := regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	if !safeIdent.MatchString(c.Username) || (c.Database != "" && !safeIdent.MatchString(c.Database)) {
		return model.Err("RECOVERY_VERIFY", "Invalid database credential identifiers")
	}
	if c.Password == "" || strings.ContainsAny(c.Password, "\r\n\x00") {
		return model.Err("RECOVERY_VERIFY", "Invalid database credential password")
	}
	return nil
}

// Evidence performs the same verification inside the selected Kubernetes deployment.
func (m *K3sManager) Evidence(ctx context.Context, name string, c model.ResourceContext) (model.DatabaseEvidence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, err := m.find(name)
	if err != nil {
		return model.DatabaseEvidence{}, err
	}
	if err := validateEvidenceCredentials(c.Credentials); err != nil {
		return model.DatabaseEvidence{}, err
	}
	versionCmd, dataCmd := evidenceCommands(item.Type, c.Credentials)
	// Keep asynchronous work bound to the controller lifetime.
	run := func(command []string) ([]byte, error) {
		args := []string{"exec", "-i", "deployment/engine", "-n", item.Network, "--", "sh", "-c", "IFS= read -r auth; export " + authEnv(item.Type, c.Credentials)[0][:strings.Index(authEnv(item.Type, c.Credentials)[0], "=")+1] + "\"$auth\"; exec \"$@\"", "hostlier"}
		args = append(args, command...)
		return m.run(ctx, args, []byte(c.Credentials.Password+"\n"))
	}
	version, err := run(versionCmd)
	if err != nil {
		return model.DatabaseEvidence{}, err
	}
	data, err := run(dataCmd)
	if err != nil {
		return model.DatabaseEvidence{}, err
	}
	return decodeEvidence(item.Type, version, data)
}

// Fence isolates or restores Kubernetes network access for an owned resource during a fenced upgrade.
// Fencing persists workflow ownership, applies a deny-all-ingress NetworkPolicy, and removes the ClusterIP
// Service while leaving loopback kubectl exec maintenance access available.
func (m *K3sManager) Fence(ctx context.Context, name string, fenced bool, c model.ResourceContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, err := m.read()
	if err != nil {
		return err
	}
	item, ok := state[name]
	if !ok || c.OperationID == "" || (item.RecoveryFence != "" && item.RecoveryFence != c.OperationID) {
		return model.Err("RECOVERY_FENCE", "Resource fence belongs to another workflow")
	}
	ns, err := m.get(ctx, "namespace", item.Network, "")
	if err != nil {
		return err
	}
	if ns == nil || !m.owned(ns, name) {
		return model.Err("RESOURCE_OWNERSHIP", "Resource namespace belongs to another owner")
	}
	svc, err := m.get(ctx, "service", "engine", item.Network)
	if err != nil {
		return err
	}
	if svc != nil {
		if !m.owned(svc, name) {
			return model.Err("RESOURCE_OWNERSHIP", "Resource service belongs to another owner")
		}
		if err = checkK3sServicePrivate(svc); err != nil {
			return err
		}
	}
	if fenced {
		item.RecoveryFence = c.OperationID
		state[name] = item
		if err = m.save(state); err != nil {
			return err
		}
		if err = m.apply(ctx, m.isolationPolicy(item.Spec, true), name); err != nil {
			return err
		}
		return m.remove(ctx, "service", "engine", item.Network, name)
	}
	if err = m.apply(ctx, m.isolationPolicy(item.Spec, false), name); err != nil {
		return err
	}
	if err = m.apply(ctx, m.engineService(item.Spec), name); err != nil {
		return err
	}
	if item.RecoveryFence != "" {
		item.RecoveryFence = ""
		state[name] = item
		return m.save(state)
	}
	return nil
}

// checkK3sServicePrivate rejects externally published Services that could bypass private-network fencing.
func checkK3sServicePrivate(svc map[string]any) error {
	spec, _ := svc["spec"].(map[string]any)
	svcType, _ := spec["type"].(string)
	if svcType != "" && svcType != "ClusterIP" {
		return model.Err("RECOVERY_FENCE", "Published database service prevents safe fencing")
	}
	if ext, ok := spec["externalIPs"].([]any); ok && len(ext) > 0 {
		return model.Err("RECOVERY_FENCE", "Published database service prevents safe fencing")
	}
	return nil
}
