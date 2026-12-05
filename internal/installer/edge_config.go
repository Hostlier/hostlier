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
	if err := atomic("/etc/systemd/system/hostlier.service", []byte(a.assets.Service), 0644); err != nil {
		return err
	}
	return a.logRotation()
}

// logRotation writes the controller log policy only where logrotate is installed.
func (a *installationRunner) logRotation() error {
	if !a.plan.Snapshot.Logrotate {
		return nil
	}
	return atomic("/etc/logrotate.d/hostlier", []byte(a.assets.Logrotate), 0644)
}

// caddyConfiguration preserves the default edge's existing ownership behavior.
func (a *installationRunner) caddyConfiguration() error {
	// An owned, already-written config may carry controller-published routes, so it is not overwritten.
	if _, err := os.Stat("/etc/hostlier/caddy.json"); !a.progress.OwnedCaddy || os.IsNotExist(err) {
		if err = atomic("/etc/hostlier/caddy.json", []byte(a.assets.Caddy), 0644); err != nil {
			return err
		}
	}
	// The full unit replaces the distribution package's unit, which fresh installs
	// no longer have; earlier Ubuntu installs get an equivalent unit that shadows it.
	if err := atomic("/etc/systemd/system/caddy.service", []byte(a.assets.CaddyUnit), 0644); err != nil {
		return err
	}
	return atomic("/etc/systemd/system/caddy.service.d/hostlier.conf", []byte(a.assets.CaddyService), 0644)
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
