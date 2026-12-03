package gitpackages

import (
	"sort"

	"hostlier/internal/packageexec"
)

// Manifest is the provider-independent catalog stored at the repository root.
type Manifest = packageexec.CatalogManifest

// Package lists explicitly published native binaries for a package implementation.
type Package = packageexec.CatalogPackage

// Artifact pins either a tracked Git blob or an HTTPS download to its native platform and SHA-256.
type Artifact = packageexec.CatalogArtifact

// decodeManifest rejects ambiguous schemas, duplicate package names and invalid executable identities.
func decodeManifest(data []byte) (Manifest, error) {
	return packageexec.DecodeCatalogManifest(data)
}

// safeArtifactURL permits secure downloads without credentials in source metadata.
func safeArtifactURL(value string) bool {
	return packageexec.SafeArtifactURL(value)
}

// catalog emits the resolved commit and deterministic platform inventories without downloading artifacts.
func catalogFromManifest(m Manifest, repository, commit string) packageexec.Catalog {
	result := packageexec.Catalog{Repository: repository, Version: commit, Packages: []packageexec.AvailablePackage{}}
	// Source-only entries have no installable platform and are omitted from discovery.
	for _, item := range m.Packages {
		// Only packages with advertised executable artifacts can be installed.
		if len(item.Artifacts) == 0 {
			continue
		}
		available := packageexec.AvailablePackage{Name: item.Name, Platforms: []packageexec.Platform{}}
		// Platform values have already passed schema and duplicate validation.
		for _, a := range item.Artifacts {
			available.Platforms = append(available.Platforms, packageexec.Platform{OS: a.OS, Arch: a.Arch})
		}
		// Output ordering must not depend on the publisher's manifest ordering.
		sort.Slice(available.Platforms, func(i, j int) bool {
			return available.Platforms[i].OS+available.Platforms[i].Arch < available.Platforms[j].OS+available.Platforms[j].Arch
		})
		result.Packages = append(result.Packages, available)
	}
	// A stable name order makes source discovery predictable for people and scripts.
	sort.Slice(result.Packages, func(i, j int) bool { return result.Packages[i].Name < result.Packages[j].Name })
	return result
}
