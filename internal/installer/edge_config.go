package installer

import "os"

// edgeConfiguration writes shared assets and only the selected proxy's owned files.
func (a *installationRunner) edgeConfiguration() error {
	// Shared Nginx gets only Hostlier service assets; its main configuration and unit stay untouched.
	if a.plan.Proxy == "nginx-existing" {
		return a.sharedNginxConfiguration()
	}
	if err := a.caddyConfiguration(); err != nil {
		return err
	}
	for path, data := range map[string]string{"/etc/systemd/system/hostlier.service": a.assets.Service, "/etc/logrotate.d/hostlier": a.assets.Logrotate} {
		if err := atomic(path, []byte(data), 0644); err != nil {
			return err
		}
	}
	return nil
}

// caddyConfiguration preserves the default edge's existing ownership behavior.
func (a *installationRunner) caddyConfiguration() error {
	// An owned, already-written config may carry controller-published routes, so it is not overwritten.
	if _, err := os.Stat("/etc/hostlier/caddy.json"); !a.progress.OwnedCaddy || os.IsNotExist(err) {
		if err = atomic("/etc/hostlier/caddy.json", []byte(a.assets.Caddy), 0644); err != nil {
			return err
		}
	}
	return atomic("/etc/systemd/system/caddy.service.d/hostlier.conf", []byte(a.assets.CaddyService), 0644)
}

// selectedPackage selects compatibility pins only for packages the plan intends to use.
func selectedPackage(o Options, name string) bool {
	return name == "Docker" && o.Runtime == "docker" && !externalDocker(o) || name == "Caddy" && o.Proxy == "caddy"
}

// inspectProxyMigration preserves the recorded edge identity across repeated initialization.
func inspectProxyMigration(p *Plan, installed Installation) {
	previous := installed.Proxy
	// Legacy installation records always refer to the original Caddy backend.
	if previous == "" {
		previous = "caddy"
	}
	if previous == "nginx" || previous == "nginx-gateway" {
		p.Errors = append(p.Errors, "This server uses the removed "+previous+" proxy mode; migrate it to nginx-existing or caddy with a reviewed reinstall.")
		return
	}
	// Moving public edge ownership requires an explicitly reviewed migration outside init.
	if previous != p.Proxy {
		p.Errors = append(p.Errors, "Proxy migration is unsupported; preserve the existing edge until an explicit migration is reviewed.")
	}
}
