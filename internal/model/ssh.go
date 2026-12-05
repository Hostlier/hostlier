package model

import (
	"context"
	"time"
)

const (
	// DefaultSSHSudoDuration is the default temporary root elevation window for managed SSH.
	DefaultSSHSudoDuration = time.Hour
	// MinSSHSudoDuration is the shortest allowed temporary sudo window.
	MinSSHSudoDuration = time.Minute
	// MaxSSHSudoDuration is the longest allowed temporary sudo window.
	MaxSSHSudoDuration = 24 * time.Hour
)

// SudoDuration validates optional temporary sudo elevation settings and returns the effective window (0 when sudo is false).
func (r SSHAccessRequest) SudoDuration() (time.Duration, error) {
	if !r.Sudo {
		if r.SudoDurationSeconds != 0 {
			return 0, Err("INVALID_REQUEST", "sudoDurationSeconds requires sudo")
		}
		return 0, nil
	}
	if r.SudoDurationSeconds == 0 {
		return DefaultSSHSudoDuration, nil
	}
	d := time.Duration(r.SudoDurationSeconds) * time.Second
	if d < MinSSHSudoDuration || d > MaxSSHSudoDuration {
		return 0, Err("INVALID_REQUEST", "SSH sudo duration must be between 1m and 24h")
	}
	return d, nil
}

// SSHAccessRequest authorizes only a public key and optional bounded sudo elevation, never a caller-selected Linux identity.
type SSHAccessRequest struct {
	PublicKey           string `json:"publicKey"`
	Sudo                bool   `json:"sudo,omitempty"`
	SudoDurationSeconds int64  `json:"sudoDurationSeconds,omitempty"`
}

// SSHAccess describes the dedicated managed account, verified server key and optional sudo expiry.
type SSHAccess struct {
	User          string `json:"user"`
	Port          int    `json:"port"`
	HostKey       string `json:"hostKey"`
	Fingerprint   string `json:"fingerprint"`
	Sudo          bool   `json:"sudo,omitempty"`
	SudoExpiresAt int64  `json:"sudoExpiresAt,omitempty"`
}

// ControllerSSHAccess is supplied only by the installed privileged server executable.
type ControllerSSHAccess interface {
	Grant(context.Context, string, SSHAccessRequest) (SSHAccess, error)
	Revoke(context.Context, string) error
}

// ControllerSSHSudoCleaner is optionally implemented by providers supporting temporary sudo revocation and expiry sweeps.
type ControllerSSHSudoCleaner interface {
	RevokeSudo(context.Context, string) error
	SweepExpiredSudo(context.Context, time.Time) error
}
