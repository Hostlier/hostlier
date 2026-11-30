package cli

import "fmt"

// wholeComposeInit distinguishes whole-document conversion from an explicitly selected app graph.
func (s *session) wholeComposeInit(apps map[string]initApp) bool {
	// A single service keeps the ordinary .hostlier output and accepts unambiguous per-app overrides.
	if len(apps) < 2 || s.flags["service"] != "" {
		return false
	}
	// Workspace discovery still requires choosing an application, even if it has several candidates.
	for _, app := range apps {
		// Only Compose declares every discovered candidate as a runtime service.
		if app.Kind != "compose" {
			return false
		}
	}
	return true
}

// initComposeProject converts all declared services without a primary-app or dependency-placement prompt.
func (s *session) initComposeProject(root string, apps map[string]initApp) error {
	// Overrides affecting one service require an explicit target in a multi-service document.
	if err := s.validateWholeComposeFlags(); err != nil {
		return err
	}
	owners, err := s.initComposeOwners(apps)
	// Cycles must fail before any output path is created, including disconnected graph components.
	if err != nil {
		return err
	}
	files, notes, err := assembleInit(apps, "", owners)
	// Every service and relationship must validate before a successful preview or write.
	if err != nil {
		return err
	}
	// Detect conflicting existing outputs consistently in both preview and write modes.
	if _, err := planInitSetup(root, files, nil); err != nil {
		return err
	}
	names := []string{}
	// Report stable normalized application names while selectors retain their original Compose names.
	for _, key := range sortedInitKeys(apps) {
		names = append(names, apps[key].Name)
	}
	// A preview contains public configuration and secret references without changing any authored input.
	if s.flags["dry-run"] != "" {
		return s.print(map[string]any{"apps": names, "kind": "compose", "files": files, "notes": notes, "dryRun": true})
	}
	// The existing exclusive writer preflights all outputs and rolls back incomplete creation.
	if err := writeInitSetup(root, files, nil); err != nil {
		return err
	}
	return s.print(map[string]any{"apps": names, "kind": "compose", "created": sortedInitKeys(files), "notes": notes})
}

// validateWholeComposeFlags avoids applying a one-service override to whichever map entry is visited first.
func (s *session) validateWholeComposeFlags() error {
	// Identity and endpoint overrides have no unambiguous target when converting several services.
	for _, key := range []string{"name", "port", "route"} {
		// Architecture remains a project-wide build selection and needs no primary service.
		if s.flags[key] != "" {
			return fmt.Errorf("Use --service NAME with --%s to choose its target; omit both to convert all Compose services", key)
		}
	}
	// Sidecar or skip policies act on the dependencies of one selected application.
	if value := s.flags["dependencies"]; value != "" && value != "apps" {
		return fmt.Errorf("Use --service NAME with dependency placement overrides; omit both flags to convert all Compose services as separate apps")
	}
	return nil
}

// initComposeOwners validates each disconnected component while retaining shared dependencies only once.
func (s *session) initComposeOwners(apps map[string]initApp) (map[string]string, error) {
	owners := map[string]string{}
	// Whole-document conversion includes services even when no depends_on edge points to them.
	for _, key := range sortedInitKeys(apps) {
		included, err := s.initDependencyOwners(apps, key)
		// The ordinary graph validator rejects cycles and invalid selections before assembling files.
		if err != nil {
			return nil, err
		}
		// Every component uses independent ownership; shared services always merge into the same identity.
		for name, owner := range included {
			owners[name] = owner
		}
	}
	return owners, nil
}
