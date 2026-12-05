package sshaccess

import "testing"

func TestSelectLoginShell(t *testing.T) {
	execSet := func(paths ...string) func(string) bool {
		present := map[string]bool{}
		for _, p := range paths {
			present[p] = true
		}
		return func(p string) bool { return present[p] }
	}

	if got := selectLoginShell("# shells\n/bin/sh\n/bin/bash\n", true, execSet("/bin/bash", "/bin/sh")); got != "/bin/bash" {
		t.Fatalf("expected /bin/bash, got %q", got)
	}
	if got := selectLoginShell("/bin/sh\n/usr/bin/bash\n", true, execSet("/usr/bin/bash", "/bin/sh")); got != "/usr/bin/bash" {
		t.Fatalf("expected /usr/bin/bash, got %q", got)
	}
	// If /etc/shells omits bash (e.g. pam_shells restriction), fall back to /bin/sh.
	if got := selectLoginShell("/bin/sh\n", true, execSet("/bin/bash", "/bin/sh")); got != "/bin/sh" {
		t.Fatalf("expected /bin/sh when bash not in /etc/shells, got %q", got)
	}
	// When /etc/shells is absent, prefer an executable bash binary.
	if got := selectLoginShell("", false, execSet("/bin/bash")); got != "/bin/bash" {
		t.Fatalf("expected /bin/bash when /etc/shells missing, got %q", got)
	}
	// When no bash is installed, fall back to /bin/sh.
	if got := selectLoginShell("/bin/sh\n/bin/bash\n", true, execSet("/bin/sh")); got != "/bin/sh" {
		t.Fatalf("expected /bin/sh fallback, got %q", got)
	}
}
