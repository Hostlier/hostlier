package iac

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hostlier/pkg/packagekit"
	"hostlier/pkg/packagekit/protected"
	"hostlier/pkg/workflow"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Package holds an immutable administrator catalog and one optional native engine.
type Package struct {
	engine  Engine
	catalog map[string]Installed
}

// New validates the catalog and constructs the existing typed package protocol.
func New(engine Engine, catalog map[string]Installed) (packagekit.Handler, error) {
	p := &Package{engine: engine, catalog: catalog}
	names, aliases, err := p.declarations()
	if err != nil {
		return nil, err
	}
	d := packagekit.Definition[Config, Prepared, State, Outputs]{Update: true, KnownInputs: true, Name: engine.Name(), Config: packagekit.Codec[Config]{Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"bundle"}, "properties": map[string]any{"bundle": map[string]any{"type": "string"}, "variables": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}}}, Validate: p.validate}, Outputs: packagekit.OutputCodec[Outputs]{Codec: packagekit.Codec[Outputs]{Schema: outputSchema(names)}, Names: names, Encode: func(o Outputs) (map[string]string, map[string]string, error) { return o.Public, o.Private, nil }}, SecretAliases: aliases, Plan: p.plan, Apply: p.apply, Inspect: p.inspect, Reconcile: p.reconcile}
	return packagekit.Define(d)
}

// declarations collects only administrator-declared outputs and credential aliases.
func (p *Package) declarations() ([]string, []string, error) {
	outputs, secrets := map[string]bool{}, map[string]bool{}
	if p.engine == nil || len(p.catalog) == 0 {
		return nil, nil, errors.New("empty engine catalog")
	}
	for name, b := range p.catalog {
		if name == "" {
			return nil, nil, errors.New("invalid bundle name")
		}
		if err := validateInstalled(b); err != nil {
			return nil, nil, err
		}
		for _, n := range b.Outputs {
			outputs[n] = true
		}
		for n := range b.SecretEnvironment {
			secrets[n] = true
		}
	}
	return sorted(outputs), sorted(secrets), nil
}

// sorted makes public declarations deterministic.
func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// outputSchema exposes the installed catalog's finite binding names.
func outputSchema(names []string) map[string]any {
	props := map[string]any{}
	for _, n := range names {
		props[n] = map[string]any{"type": "string"}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "properties": props}
}

// validate refuses unknown bundles and unsafe variable names without interpreting paths or commands.
func (p *Package) validate(c Config) error {
	if _, ok := p.catalog[c.Bundle]; !ok {
		return errors.New("unknown installed bundle")
	}
	for k := range c.Variables {
		if !bindingName.MatchString(k) {
			return errors.New("invalid variable name")
		}
	}
	return nil
}

// hash computes a private canonical identity without exposing source values.
func hash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// operation binds all resolved intent while remaining stable between lifecycle actions.
func operation(r workflow.Request) string { r.Action = ""; r.Prepared = nil; return hash(r) }

// session creates host-selected durable storage and an isolated disposable program.
func (p *Package) session(c packagekit.Call[Config, State]) (*protected.Store, Execution, func(), error) {
	if c.Request.Host == nil || c.Request.Host.StateDir == "" || c.Request.Key == "" {
		return nil, Execution{}, nil, errors.New("host storage required")
	}
	root := filepath.Join(c.Request.Host.StateDir, "iac-"+p.engine.Name())
	store, err := protected.Open(root)
	if err != nil {
		return nil, Execution{}, nil, err
	}
	backend := filepath.Join(root, "owner-"+hash(c.Request.Key))
	if err = privateBackend(backend); err != nil {
		return nil, Execution{}, nil, err
	}
	workspace, clean, err := store.Workspace(c.Request.Key, operation(c.Request))
	if err != nil {
		return nil, Execution{}, nil, err
	}
	e := Execution{Installed: p.catalog[c.Config.Bundle], Workspace: workspace, Backend: backend, Owner: c.Request.Key, Operation: operation(c.Request), Variables: map[string]string{}, Environment: map[string]string{}, SecretVariables: map[string]bool{}}
	if err = e.Installed.Bundle.Materialize(workspace); err != nil {
		clean()
		return nil, e, nil, err
	}
	if err = configureExecution(&e, c); err != nil {
		clean()
		return nil, e, nil, err
	}
	return store, e, clean, nil
}

// configureExecution resolves known variables and explicitly mapped credentials.
func configureExecution(e *Execution, c packagekit.Call[Config, State]) error {
	if e.Variables == nil {
		e.Variables = map[string]string{}
	}
	if e.SecretVariables == nil {
		e.SecretVariables = map[string]bool{}
	}
	if e.Environment == nil {
		e.Environment = map[string]string{}
	}
	for k, v := range c.Config.Variables {
		if !bindingName.MatchString(k) {
			return errors.New("invalid variable name")
		}
		e.Variables[k] = v
	}
	for k, v := range c.Request.Inputs {
		if !bindingName.MatchString(k) {
			return errors.New("invalid input variable name")
		}
		if _, ok := e.Variables[k]; ok {
			return errors.New("duplicate input variable")
		}
		e.Variables[k] = v
		e.SecretVariables[k] = true
	}
	for alias, value := range c.Request.Secrets {
		env, ok := e.Installed.SecretEnvironment[alias]
		if !ok {
			return errors.New("credential not configured for bundle")
		}
		e.Environment[env] = value
	}
	return nil
}

// binding pins the native revision and full immutable installed toolchain.
func (p *Package) binding(e Execution) (protected.Binding, error) {
	digest, err := e.Installed.Bundle.Digest()
	if err != nil {
		return protected.Binding{}, err
	}
	revision, err := p.engine.Revision(e)
	if err != nil {
		return protected.Binding{}, err
	}
	return protected.Binding{Owner: e.Owner, Operation: e.Operation, Config: e.Operation, Executable: executableDigest(), Bundle: hash(e.Installed), Source: digest, Backend: hash(e.Backend), State: revision}, nil
}

// executableDigest pins the adapter process alongside its external toolchain.
func executableDigest() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// plan persists native saved plans encrypted and publishes only constructed summaries.
func (p *Package) plan(ctx context.Context, c packagekit.Call[Config, State]) (packagekit.Plan[Prepared], error) {
	store, e, clean, err := p.session(c)
	if err != nil {
		return packagekit.Plan[Prepared]{}, err
	}
	defer clean()
	unlock, err := store.Lock(e.Owner)
	if err != nil {
		return packagekit.Plan[Prepared]{}, err
	}
	defer unlock()
	if err = unresolved(e); err != nil {
		return packagekit.Plan[Prepared]{}, err
	}
	raw, summary, err := p.engine.Plan(ctx, e)
	if err != nil {
		return packagekit.Plan[Prepared]{}, err
	}
	binding, err := p.binding(e)
	if err != nil {
		return packagekit.Plan[Prepared]{}, err
	}
	handle, err := store.Save(binding, raw, 24*time.Hour)
	summary = append([]string{p.engine.Guarantee(), "Recovery verifies recorded checkpoint state; live provider drift is not refreshed."}, summary...)
	return packagekit.Plan[Prepared]{Prepared: Prepared{Artifact: handle, Binding: binding}, Summary: summary}, err
}
