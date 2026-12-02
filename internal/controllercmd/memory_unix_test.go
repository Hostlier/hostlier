//go:build linux || darwin

package controllercmd

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"hostlier/internal/client"
	cloudmemory "hostlier/packages/cloud-sdk-go/memory"
)

func TestMemoryDaemonStartsWithoutContainerEngine(t *testing.T) {
	// Keep the Unix-domain socket path below macOS's 104-byte limit.
	tmp, pathErr := os.MkdirTemp("", "hm-")
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	base, pathErr := filepath.EvalSymlinks(tmp)
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	source := filepath.Join(base, "existing")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(base, "config.yaml")
	if err := os.WriteFile(cfg, []byte("version: 1\ndomains: [example.com]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	socket := filepath.Join(base, "controller.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"run", "--mode", "memory", "--memory-root", source, "--state-dir", filepath.Join(base, "state"), "--config", cfg, "--hostname", "storage.example.com", "--port", strconv.Itoa(port), "--socket", socket}, bytes.NewReader(nil), &out, &out)
	}()
	api, err := client.NewGRPC(client.Options{SocketPath: socket})
	if err != nil {
		t.Fatal(err)
	}
	ready := false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("daemon exited before readiness: %v %s", err, out.String())
		default:
		}
		var result map[string]any
		requestCtx, requestCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		err = api.Request(requestCtx, "GET", "/v1/memory", nil, &result)
		requestCancel()
		if err == nil {
			if result["mode"] != "memory" {
				t.Fatal(result)
			}
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ready {
		storage, err := cloudmemory.OpenController(ctx, cloudmemory.ControllerOptions{SocketPath: socket})
		if err != nil {
			t.Fatal(err)
		}
		defer storage.Close()
		project := cloudmemory.Project{Version: 3, Kind: "memory", Name: "library", Exports: map[string]cloudmemory.Export{
			"files": {Path: source, Protocols: []string{"webdav"}},
		}}
		plan, err := storage.Plan(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		first, err := storage.Apply(ctx, plan)
		if err != nil || first.Status != "succeeded" {
			t.Fatalf("memory apply: %+v %v", first, err)
		}
		again, err := storage.Apply(ctx, plan)
		if err != nil || again.ID != first.ID {
			t.Fatalf("memory apply replay: %+v %v", again, err)
		}
		if _, err := storage.Stop(ctx, "library"); err != nil {
			t.Fatal(err)
		}
		app, err := storage.Status(ctx, "library")
		if err != nil || app.Status != "stopped" {
			t.Fatalf("stopped memory deployment: %+v %v", app, err)
		}
		if _, err := storage.Start(ctx, "library"); err != nil {
			t.Fatal(err)
		}
		grantPath := filepath.Join(base, "grant.json")
		grant, err := storage.Grant(ctx, "library", "files", cloudmemory.GrantOptions{Output: grantPath})
		if err != nil || grant.ID == "" || !grant.ReadOnly {
			t.Fatalf("read grant: %+v %v", grant, err)
		}
		if _, err := storage.Grant(ctx, "library", "files", cloudmemory.GrantOptions{Output: grantPath}); !os.IsExist(err) {
			t.Fatalf("grant file overwrite: %v", err)
		}
		if err := storage.Revoke(ctx, "library", grant.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := storage.Delete(ctx, "library"); err != nil {
			t.Fatal(err)
		}
		apps, err := storage.List(ctx)
		if err != nil || len(apps) != 0 {
			t.Fatalf("memory inventory: %+v %v", apps, err)
		}
	}
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("daemon failed to stop")
	}
	if !ready {
		t.Fatalf("memory daemon never became ready: %s", out.String())
	}
}
