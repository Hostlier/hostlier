package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"hostlier/pkg/packagekit"
	"hostlier/pkg/workflow"
	"hostlier/pkg/workflowkit"
)

// copyWorkflowSDK packages one public SDK with private compatibility protocols and generated RPC types.
func copyWorkflowSDK(directory, module string) error {
	imports := strings.NewReplacer(`"hostlier/pkg/workflow"`, `"`+module+`/hostlierworkflow/internal/deployment"`, `"hostlier/pkg/packagekit"`, `"`+module+`/hostlierworkflow/internal/packagekit"`, `"hostlier/internal/controlrpc"`, `"`+module+`/hostlierworkflow/internal/controlrpc"`)
	sources := map[string]fs.FS{"": workflowkit.Sources(), "internal/deployment": workflow.Sources(), "internal/packagekit": packagekit.Sources()}
	// All public and compatibility sources come from this CLI's exact controller version.
	for prefix, source := range sources {
		// No partial SDK tree is published.
		if err := copyWorkflowTree(directory, prefix, source, imports); err != nil {
			return err
		} // No partial SDK tree is published.
	}
	data, err := cloudSDKAssets.ReadFile("cloud_sdk_assets/controller.pb.go.txt")
	// Reuse the generated controller schema already shipped for direct SDK connections.
	if err != nil {
		return err
	}
	path := filepath.Join(directory, "internal/controlrpc")
	// RPC types remain private implementation details of the unified SDK.
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	// Complete the native transport before publication.
	if err := os.WriteFile(filepath.Join(path, "controller.pb.go"), data, 0644); err != nil {
		return err
	} // Complete the native transport before publication.
	return os.WriteFile(filepath.Join(directory, ".hostlier-workflow-sdk"), []byte("bundled\n"), 0644)
}

// copyWorkflowTree rewrites only known repository imports into the installed SDK's private packages.
func copyWorkflowTree(root, prefix string, source fs.FS, imports *strings.Replacer) error {
	entries, err := fs.ReadDir(source, ".")
	// Only explicitly embedded source files are included in the installation.
	if err != nil {
		return err
	}
	path := filepath.Join(root, prefix)
	// Shared protocol implementation stays below the SDK-owned staging directory.
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	for _, entry := range entries { // Copy the complete bounded embedded source set.
		data, err := fs.ReadFile(source, entry.Name())
		// Missing source invalidates the installation.
		if err != nil {
			return err
		} // Missing source invalidates the installation.
		if err := os.WriteFile(filepath.Join(path, entry.Name()), []byte(imports.Replace(string(data))), 0644); err != nil {
			return err
		} // Import rewrites never evaluate source code.
	}
	return nil
}

// workflowSDKRequirements reuses the existing offline dependency installer without lowering user versions.
func (s *session) workflowSDKRequirements(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	// Re-read the destination module immediately before applying additive requirements.
	if err != nil {
		return err
	}
	module, err := modfile.ParseLax("go.mod", raw, nil)
	// A concurrently invalidated module must stop installation before dependency changes.
	if err != nil {
		return err
	}
	data, err := cloudSDKAssets.ReadFile("cloud_sdk_assets/cloudsdk.sums.txt")
	// Native invocation needs only the existing Connect and protobuf runtime dependencies.
	if err != nil {
		return err
	}
	var sums []string
	// Do not introduce dependencies used only by the separate application provisioning client.
	for _, line := range strings.Split(string(data), "\n") {
		// Preserve exact checksums shipped with this CLI.
		if strings.HasPrefix(line, "connectrpc.com/connect ") || strings.HasPrefix(line, "google.golang.org/protobuf ") {
			sums = append(sums, line)
		} // Preserve exact checksums shipped with this CLI.
	}
	return addGoSDKRequirements(s, root, module, []byte(strings.Join(sums, "\n")))
}
