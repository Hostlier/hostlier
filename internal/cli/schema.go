package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"hostlier/internal/model"
	hostlierschema "hostlier/schema"
)

const schemaHelp = `Schema: hostlier schema [--output FILE] [--force] [--json]
Prints the embedded Draft 2020-12 JSON Schema for .hostlier, hostlier.toml, and hostlier.json manifests.
Use --output FILE to write the schema to disk (refuses to overwrite existing files without --force).
Works offline without a controller or source checkout. Full guide: hostlier skills show schema`

// schema prints or writes the embedded .hostlier JSON Schema offline.
func (s *session) schema() error {
	if err := s.validateSchemaArguments(); err != nil {
		return err
	}
	if output := s.flags["output"]; output != "" {
		return s.writeSchemaFile(output)
	}
	if s.flags["toon"] != "" {
		var doc any
		if err := json.Unmarshal(hostlierschema.HostlierJSON, &doc); err != nil {
			return err
		}
		return s.print(doc)
	}
	if _, err := s.out.Write(hostlierschema.HostlierJSON); err != nil {
		return err
	}
	if len(hostlierschema.HostlierJSON) == 0 || hostlierschema.HostlierJSON[len(hostlierschema.HostlierJSON)-1] != '\n' {
		_, err := fmt.Fprintln(s.out)
		return err
	}
	return nil
}

// validateSchemaArguments rejects unexpected positionals and unsupported flags.
func (s *session) validateSchemaArguments() error {
	if len(s.parsed.args) > 1 {
		return model.Err("ARGUMENTS", schemaHelp)
	}
	allowed := map[string]bool{"output": true, "force": true, "json": true, "toon": true}
	for flag, value := range s.flags {
		if !allowed[flag] || value == "" {
			return model.Err("ARGUMENTS", "Invalid schema option --"+flag+"\n"+schemaHelp)
		}
	}
	if s.flags["force"] != "" && s.flags["output"] == "" {
		return model.Err("ARGUMENTS", "--force requires --output FILE\n"+schemaHelp)
	}
	return nil
}

// writeSchemaFile atomically writes the embedded JSON Schema to a local path.
func (s *session) writeSchemaFile(rawPath string) error {
	target, err := filepath.Abs(resolveSkillsPath(s.cwd, rawPath))
	if err != nil {
		return err
	}
	if info, statErr := os.Lstat(target); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return model.Err("ARGUMENTS", "Refusing to write schema to symlink or directory: "+target)
		}
		if s.flags["force"] == "" {
			return model.Err("CONFLICT", "File already exists (use --force to overwrite): "+target)
		}
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".hostlier-schema-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(hostlierschema.HostlierJSON); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	if s.flags["json"] != "" || s.flags["toon"] != "" {
		return s.print(map[string]any{"path": target, "bytes": len(hostlierschema.HostlierJSON)})
	}
	_, err = fmt.Fprintf(s.out, "wrote %s (%d bytes)\n", target, len(hostlierschema.HostlierJSON))
	return err
}
