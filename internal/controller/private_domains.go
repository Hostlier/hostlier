package controller

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"os"
	"time"

	"hostlier/internal/config"
	"hostlier/internal/model"
)

// privateCertificateInterval bounds how quickly rotated certificate files reach the edge.
const privateCertificateInterval = time.Minute

// privateCertificateReconciler is implemented by runtimes whose edge renders private-domain certificates.
type privateCertificateReconciler interface {
	ReconcilePrivateCertificates(context.Context) (bool, error)
}

// checkRouteVisibility keeps every route's declared exposure consistent with its domain's network policy.
func (c *Controller) checkRouteVisibility(project model.Project, route model.Route) error {
	exposure := model.ExposurePublic
	// Legacy v1 projects and workflow APIs carry no endpoint and are public.
	if project.Endpoint != nil {
		exposure = project.Endpoint.Exposure
	}
	domain, policy := config.PrivateDomainFor(route.Hostname, c.opts.Config.Private)
	switch {
	case exposure == model.ExposureInternal && policy == nil:
		return model.Err("ROUTE_NOT_PRIVATE", "Internal route "+route.URL+" must use a private domain; declare its domain under private in the server configuration")
	case exposure != model.ExposureInternal && policy != nil:
		return model.Err("ROUTE_PRIVATE", "Route "+route.URL+" is under private domain "+domain+"; set exposure: internal")
	case policy != nil && policy.TLS.Mode == model.TLSFiles:
		return certificateCovers(policy.TLS.Certificate, route.Hostname, domain)
	}
	return nil
}

// certificateCovers rejects a file-backed private route before deployment when the served certificate cannot match it.
func certificateCovers(path, host, domain string) error {
	file, err := os.Open(path)
	if err != nil {
		return model.Err("PRIVATE_TLS", "Cannot read the certificate for private domain "+domain)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return model.Err("PRIVATE_TLS", "Cannot read the certificate for private domain "+domain)
	}
	block, _ := pem.Decode(data)
	// The first block of a served chain is the leaf certificate.
	if block == nil || block.Type != "CERTIFICATE" {
		return model.Err("PRIVATE_TLS", "Certificate for private domain "+domain+" is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return model.Err("PRIVATE_TLS", "Certificate for private domain "+domain+" cannot be parsed")
	}
	// A wildcard covers exactly one label, so deeper hostnames need their own certificate.
	if leaf.VerifyHostname(host) != nil {
		return model.Err("PRIVATE_TLS", "Certificate for private domain "+domain+" does not cover "+host)
	}
	return nil
}

// privateConfigFingerprint returns a deterministic fingerprint for private-domain policies, or "" when absent.
func privateConfigFingerprint(private map[string]model.PrivateDomain) string {
	if len(private) == 0 {
		return ""
	}
	return config.Fingerprint(private)
}

// startPrivateCertificateMonitor syncs private-domain edge config on startup and reloads rotated files.
func (c *Controller) startPrivateCertificateMonitor() {
	monitor, ok := c.opts.Runtime.(privateCertificateReconciler)
	// Public-only servers without pending private cleanup and adapters without Caddy have nothing to reconcile.
	if !ok || (len(c.opts.Config.Private) == 0 && !c.privateCleanupNeeded) {
		return
	}
	cleanupOnly := len(c.opts.Config.Private) == 0
	c.wg.Add(1)
	go func() { // The controller lifecycle owns and cancels this single bounded monitor.
		defer c.wg.Done()
		// Apply edited or removed private-domain settings promptly on startup instead of waiting one interval.
		if err := c.reconcilePrivateCertificates(monitor); err == nil && cleanupOnly {
			return
		}
		ticker := time.NewTicker(privateCertificateInterval)
		defer ticker.Stop()
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-ticker.C:
				if err := c.reconcilePrivateCertificates(monitor); err == nil && cleanupOnly {
					return
				}
			}
		}
	}()
}

// reconcilePrivateCertificates serializes certificate reloads with approved deployment operations.
func (c *Controller) reconcilePrivateCertificates(monitor privateCertificateReconciler) error {
	c.execMu.Lock()
	defer c.execMu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	defer cancel()
	// A failed reload keeps serving the previously loaded certificate and retries next tick.
	_, err := monitor.ReconcilePrivateCertificates(ctx)
	if err != nil && c.ctx.Err() == nil {
		c.mu.Lock()
		c.log("Private domain edge sync failed: "+err.Error(), "", "warn")
		c.mu.Unlock()
	}
	return err
}
