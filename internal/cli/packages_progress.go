package cli

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/term"
)

// progressWriter reports bounded phase and byte-transfer updates to stderr without polluting stdout.
type progressWriter struct {
	out           io.Writer
	tty           bool
	name          string
	total         int64
	lastMilestone int
}

// newUploadProgress initializes progress reporting for one package transfer.
func (s *session) newUploadProgress(name string, total int64) *progressWriter {
	return &progressWriter{out: s.errOut, tty: errTerminal(s.errOut), name: name, total: total}
}

// errTerminal reports whether stderr is an interactive terminal supporting carriage-return updates.
func errTerminal(out io.Writer) bool {
	file, ok := out.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// packageProgress prints one concise lifecycle line to stderr.
func (s *session) packageProgress(format string, args ...any) {
	// Skip status output when no error stream was configured.
	if s.errOut == nil {
		return
	}
	fmt.Fprintf(s.errOut, format+"\n", args...)
}

// packageSourceLabel returns a short public label for the selected catalog source.
func (s *session) packageSourceLabel() string {
	// GitHub release mode reports OWNER/REPO directly.
	if s.flags["github"] != "" {
		return s.flags["github"]
	}
	return s.packageRepository()
}

// remotePackageLabel returns the target profile or socket description for progress output.
func (s *session) remotePackageLabel() string {
	// Prefer the resolved profile name before falling back to an explicit socket label.
	if name := defaultValue(s.masterProfile, s.flags["server"]); name != "" {
		return name
	}
	return "server"
}

// start announces the beginning of an upload in non-TTY mode.
func (p *progressWriter) start() {
	// Interactive terminals render live inline updates on the first chunk.
	if p.out == nil || p.tty {
		return
	}
	fmt.Fprintf(p.out, "Uploading %s (%s)...\n", p.name, formatByteSize(p.total))
}

// update renders inline TTY progress or bounded 25% milestones for non-TTY logs.
func (p *progressWriter) update(sent int64) {
	// Ignore empty transfers or nil writers.
	if p.out == nil || p.total <= 0 {
		return
	}
	percent := int((sent * 100) / p.total)
	// Interactive terminals overwrite one progress line cleanly in place.
	if p.tty {
		p.updateTTY(sent, percent)
		return
	}
	milestone := (percent / 25) * 25
	// Non-TTY logs print only 25%, 50%, 75%, and 100% milestones to stay readable.
	if milestone > p.lastMilestone && milestone > 0 {
		p.lastMilestone = milestone
		fmt.Fprintf(p.out, "Uploading %s: %s / %s (%d%%)\n", p.name, formatByteSize(sent), formatByteSize(p.total), milestone)
	}
}

// updateTTY refreshes a single terminal progress line and terminates it at completion.
func (p *progressWriter) updateTTY(sent int64, percent int) {
	suffix := ""
	// Finish the inline progress line with a newline once all bytes are acknowledged.
	if sent >= p.total {
		suffix = "\n"
	}
	fmt.Fprintf(p.out, "\rUploading %s: %s / %s (%d%%)\033[K%s", p.name, formatByteSize(sent), formatByteSize(p.total), percent, suffix)
}

// finish clears an interrupted inline TTY line so subsequent errors begin on a fresh line.
func (p *progressWriter) finish(sent int64) {
	// Emit a trailing newline only when an inline TTY update was left incomplete.
	if p.out != nil && p.tty && sent > 0 && sent < p.total {
		fmt.Fprintln(p.out)
	}
}

// formatByteSize renders human-friendly byte counts for transfer progress messages.
func formatByteSize(bytes int64) string {
	const (
		kib = 1024
		mib = 1024 * 1024
	)
	// Show megabytes with one decimal place for typical compiled package binaries.
	if bytes >= mib {
		return fmt.Sprintf("%.1f MiB", float64(bytes)/float64(mib))
	}
	// Show kilobytes for small fixture binaries and scripts.
	if bytes >= kib {
		return fmt.Sprintf("%.1f KiB", float64(bytes)/float64(kib))
	}
	return fmt.Sprintf("%d B", bytes)
}
