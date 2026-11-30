package runtime

import (
	"hostlier/internal/model"
	"maps"
	"os"
	"slices"
	"strings"
)

// dockerServerBinds names existing daemon-host paths without copying or creating their contents.
func dockerServerBinds(p model.Project) []any {
	mounts := []any{}
	// Docker's structured bind API rejects absent sources instead of implicitly creating directories.
	for _, name := range slices.Sorted(maps.Keys(p.Binds)) {
		bind := p.Binds[name]
		mounts = append(mounts, map[string]any{"Type": "bind", "Source": bind.Source, "Target": bind.Mount, "ReadOnly": bind.ReadOnly, "BindOptions": map[string]any{"Propagation": "rprivate"}})
	}
	return mounts
}

// appendK3sServerBinds gives each container explicit node paths and preserves read-only intent.
func appendK3sServerBinds(pod, container map[string]any, p model.Project, member string) {
	// Deployment resolves each source to a non-creating File or Directory hostPath check.
	for _, name := range slices.Sorted(maps.Keys(p.Binds)) {
		bind := p.Binds[name]
		id := "bind-" + shortHash(member+"/"+name)
		volumes, _ := pod["volumes"].([]any)
		pod["volumes"] = append(volumes, map[string]any{"name": id, "hostPath": map[string]any{"path": bind.Source}})
		mounts, _ := container["volumeMounts"].([]any)
		// Preserve legacy typed volume mounts before adding heterogeneous mount policies.
		if typed, ok := container["volumeMounts"].([]map[string]string); ok {
			for _, mount := range typed { // Existing persistent storage must remain attached.
				mounts = append(mounts, mount)
			}
		}
		container["volumeMounts"] = append(mounts, map[string]any{"name": id, "mountPath": bind.Mount, "readOnly": bind.ReadOnly, "mountPropagation": "None"})
	}
}

// resolveK3sServerBinds checks server-local sources and makes Kubernetes reject missing paths on scheduled nodes.
func resolveK3sServerBinds(manifests []map[string]any) error {
	// Only deployment pod volumes carry the imported host filesystem declarations.
	for _, object := range manifests {
		if object["kind"] != "Deployment" {
			continue
		}
		pod := object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		for _, entry := range pod["volumes"].([]any) {
			volume := entry.(map[string]any)
			host, ok := volume["hostPath"].(map[string]any)
			if !ok {
				continue
			}
			// Only imported bind mounts use this resolution contract; unrelated host volumes retain their policy.
			name, _ := volume["name"].(string)
			if !strings.HasPrefix(name, "bind-") {
				continue
			}
			if err := resolveK3sBindType(host); err != nil {
				return err
			}

		}
	}
	return nil
}

// resolveK3sBindType chooses an existing-path check rather than a DirectoryOrCreate or FileOrCreate request.
func resolveK3sBindType(host map[string]any) error {
	source, _ := host["path"].(string)
	info, err := os.Stat(source)
	// Device files and missing paths cannot become ordinary application binds.
	if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
		return model.Err("BIND_SOURCE", "Server bind source must be an existing file or directory")
	}
	kind := "File"
	// Directories use a mandatory existence/type check on the scheduled node.
	if info.IsDir() {
		kind = "Directory"
	}
	host["type"] = kind
	return nil
}
