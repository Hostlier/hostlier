package model

import (
	"context"
	"io"
)

// DatabaseItem is a hashed Redis value with its absolute native expiration time.
type DatabaseItem struct {
	Key     string `json:"key"`
	Hash    string `json:"hash"`
	Expires int64  `json:"expires"`
}

// DatabaseEvidence retains native version and content checks without exposing row values.
type DatabaseEvidence struct {
	Engine  string         `json:"engine"`
	Version string         `json:"version"`
	Digest  string         `json:"digest"`
	Items   []DatabaseItem `json:"items,omitempty"`
}

// DatabaseRecoveryManager separates read verification and persistent network fencing from general lifecycle authority.
type DatabaseRecoveryManager interface {
	Evidence(context.Context, string, ResourceContext) (DatabaseEvidence, error)
	Fence(context.Context, string, bool, ResourceContext) error
}

// StreamingBackupManager streams native engine backups and restores without imposing
// the legacy 64 MiB in-memory buffer limit.
type StreamingBackupManager interface {
	BackupTo(context.Context, string, ResourceContext, io.Writer) (int64, error)
	RestoreFrom(context.Context, string, io.Reader, int64, ResourceContext) error
}

// VolumeBackupManager streams verified application volume archives for backup and recovery.
type VolumeBackupManager interface {
	BackupVolumeTo(ctx context.Context, app, volume string, dst io.Writer) (int64, error)
	RestoreVolumeFrom(ctx context.Context, app, volume string, src io.Reader, size int64) error
}
