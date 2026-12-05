package packageexec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
)

// CatalogManifest is the provider-independent catalog stored at the repository root.
type CatalogManifest struct {
	Version  int              `json:"version"`
	Packages []CatalogPackage `json:"packages"`
}

// CatalogPackage lists explicitly published native binaries for a package implementation.
type CatalogPackage struct {
	Name      string            `json:"name"`
	Artifacts []CatalogArtifact `json:"artifacts"`
}

// CatalogArtifact pins either a tracked Git blob or an HTTPS download to its native platform and SHA-256.
type CatalogArtifact struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Path   string `json:"path,omitempty"`
	URL    string `json:"url,omitempty"`
	SHA256 string `json:"sha256"`
}

// DecodeCatalogManifest rejects ambiguous schemas, duplicate package names and invalid executable identities.
func DecodeCatalogManifest(data []byte) (CatalogManifest, error) {
	var manifest CatalogManifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	// Catalog evolution requires an explicit supported schema version.
	if decoder.Decode(&manifest) != nil || manifest.Version != 1 || decoder.Decode(new(any)) != io.EOF {
		return manifest, fmt.Errorf("invalid hostlier-packages.json catalog; expected schema version 1")
	}
	seen := map[string]bool{}
	// Package identity must be unique within the pinned catalog.
	for _, item := range manifest.Packages {
		// Duplicate names cannot select a different implementation depending on iteration order.
		if !ValidName(item.Name) || seen[item.Name] {
			return manifest, fmt.Errorf("invalid or duplicate catalog package name")
		}
		seen[item.Name] = true
		// Every advertised platform must have one complete binary location and integrity identity.
		if err := validateCatalogArtifacts(item.Artifacts); err != nil {
			return manifest, err
		}
	}
	return manifest, nil
}

// validateCatalogArtifacts prevents ambiguous platform selection and locations outside the supported transfer model.
func validateCatalogArtifacts(artifacts []CatalogArtifact) error {
	seen := map[string]bool{}
	// One package version can contain at most one artifact for each native target.
	for _, a := range artifacts {
		target := a.OS + "/" + a.Arch
		// Check integrity independently from the untrusted filename or location.
		if !supportedCatalogArtifact(a) || !ValidDigest(a.SHA256) || seen[target] {
			return fmt.Errorf("invalid or duplicate catalog artifact")
		}
		seen[target] = true
		// Validate the single declared path or HTTPS URL.
		if err := validateCatalogLocation(a); err != nil {
			return err
		}
	}
	return nil
}

// validateCatalogLocation ensures each artifact names exactly one safe blob path or HTTPS URL.
func validateCatalogLocation(a CatalogArtifact) error {
	// A binary must come from exactly one bounded source.
	if (a.Path == "") == (a.URL == "") {
		return fmt.Errorf("catalog artifact requires exactly one path or url")
	}
	// Blob paths are relative to the pinned Git tree and cannot contain revision expressions.
	if a.Path != "" && !safeCatalogPath(a.Path) {
		return fmt.Errorf("invalid catalog artifact path")
	}
	// Remote artifacts require HTTPS independently of the Git repository's transport.
	if a.URL != "" && !SafeArtifactURL(a.URL) {
		return fmt.Errorf("catalog artifacts require HTTPS URLs without embedded credentials")
	}
	return nil
}

// supportedCatalogArtifact matches the native executable formats validated by the installer.
func supportedCatalogArtifact(a CatalogArtifact) bool {
	return (a.OS == "linux" || a.OS == "darwin" || a.OS == "windows") && (a.Arch == "amd64" || a.Arch == "arm64")
}

// safeCatalogPath accepts a literal relative Git-tree path without traversal or Git expression syntax.
func safeCatalogPath(value string) bool {
	return len(value) > 0 && len(value) <= 250 && value != "." && value != ".." && path.Clean(value) == value && !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "../") && !strings.ContainsAny(value, ":\\\x00\r\n\t*?[")
}

// SafeArtifactURL permits secure downloads without credentials in source metadata.
func SafeArtifactURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == "" && len(value) <= 4096
}

// SelectArtifact requires one exact package name and server target from the pinned catalog.
func (m CatalogManifest) SelectArtifact(name string, target Platform) (CatalogArtifact, error) {
	// Package names are data, never paths or executable build commands.
	for _, item := range m.Packages {
		// Other packages cannot provide implicit fallback implementations.
		if item.Name != name {
			continue
		}
		// The server's actual target selects its advertised native binary.
		for _, a := range item.Artifacts {
			// Exact platform matching prevents accidental laptop-architecture installation.
			if a.OS == target.OS && a.Arch == target.Arch {
				return a, nil
			}
		}
	}
	return CatalogArtifact{}, fmt.Errorf("catalog has no %s package for %s/%s", name, target.OS, target.Arch)
}
