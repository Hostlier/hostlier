package memory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// StartOptions configures a local foreground hostlier-controller memory daemon.
type StartOptions struct {
	MemoryRoot, StateDirectory, Hostname     string
	ConfigPath, SocketPath, ControllerBinary string
	Port                                     int
	StartupTimeout                           time.Duration
	Stderr                                   io.Writer
}

// Process owns a foreground hostlier-controller process.
type Process struct {
	SocketPath string
	Port       int
	process    *os.Process
	done       chan struct{}
	err        error
}

// StartController starts the installed controller binary on this host.
// Cancellation or Stop shuts down this process and retains its state and data.
func StartController(ctx context.Context, options StartOptions) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, errors.New("memory controllers require macOS or Linux")
	}
	if options.Port == 0 {
		options.Port = 7465
	}
	if options.StartupTimeout == 0 {
		options.StartupTimeout = 30 * time.Second
	}
	if !filepath.IsAbs(options.StateDirectory) || !filepath.IsAbs(options.MemoryRoot) || options.Hostname == "" || options.Port < 1 || options.Port > 65535 || options.StartupTimeout < 0 {
		return nil, errors.New("supply absolute memory root and state paths, a hostname, and a valid port and startup timeout")
	}
	if options.SocketPath == "" {
		options.SocketPath = filepath.Join(options.StateDirectory, "controller.sock")
	}
	if !filepath.IsAbs(options.SocketPath) || options.ConfigPath != "" && !filepath.IsAbs(options.ConfigPath) {
		return nil, errors.New("memory config and socket paths must be absolute")
	}
	root, err := os.Lstat(options.MemoryRoot)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(options.StateDirectory) != options.StateDirectory || !root.IsDir() {
		return nil, errors.New("use a canonical state path and an existing memory root directory")
	}
	for directory := options.StateDirectory; filepath.Dir(directory) != directory; directory = filepath.Dir(directory) {
		info, err := os.Lstat(directory)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if info != nil && !info.IsDir() {
			return nil, errors.New("memory controller state must use directories without symlinks")
		}
	}
	if err := os.MkdirAll(options.StateDirectory, 0700); err != nil {
		return nil, err
	}
	if options.ConfigPath == "" {
		options.ConfigPath = filepath.Join(options.StateDirectory, "config.yaml")
		if err := initializeMemoryConfig(options.ConfigPath, options.Hostname); err != nil {
			return nil, err
		}
	}
	if options.ControllerBinary == "" {
		options.ControllerBinary = "hostlier-controller"
	}
	args := []string{"run", "--mode", "memory", "--memory-root", options.MemoryRoot, "--state-dir", options.StateDirectory,
		"--config", options.ConfigPath, "--hostname", options.Hostname, "--host", "127.0.0.1", "--port", strconv.Itoa(options.Port), "--socket", options.SocketPath}
	cmd := exec.CommandContext(ctx, options.ControllerBinary, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Stderr = options.Stderr
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	process := &Process{SocketPath: options.SocketPath, Port: options.Port, process: cmd.Process, done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, err := reader.ReadSlice('\n')
		var status struct{ Running bool }
		if err != nil || json.Unmarshal(line, &status) != nil || !status.Running {
			ready <- errors.New("memory controller did not report readiness")
		} else {
			ready <- nil
		}
		_, _ = io.Copy(io.Discard, reader)
		process.err = cmd.Wait()
		close(process.done)
	}()
	timer := time.NewTimer(options.StartupTimeout)
	defer timer.Stop()
	select {
	case err = <-ready:
		if err == nil {
			err = ctx.Err()
		}
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = errors.New("memory controller startup timed out")
	}
	if err != nil {
		if stopErr := process.Stop(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
		return nil, err
	}
	return process, nil
}

func initializeMemoryConfig(path, hostname string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".memory-config-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(map[string]any{"version": 1, "domains": []string{hostname}})
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("memory controller config must be a regular file")
		}
	}
	return nil
}

func (p *Process) Wait() error {
	<-p.done
	return p.err
}

func (p *Process) Stop() error {
	if err := p.process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
		return p.err
	case <-timer.C:
		if err := p.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("stop memory controller: %w", err)
		}
		<-p.done
		return errors.New("memory controller did not shut down gracefully")
	}
}
