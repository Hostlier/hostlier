package resources

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"hostlier/internal/model"
)

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// BackupTo streams an engine-native snapshot directly to dst without the 64 MiB memory limit.
func (m *Manager) BackupTo(ctx context.Context, name string, operation model.ResourceContext, dst io.Writer) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, err := m.find(name)
	if err != nil {
		return 0, err
	}
	c := operation.Credentials
	if err = validateCredentials(item.Type, c); err != nil {
		return 0, err
	}
	cw := &countingWriter{w: dst}
	if err = m.backupEngineStream(ctx, item, c, cw); err != nil {
		return 0, err
	}
	if cw.n == 0 {
		return 0, model.Err("BACKUP_LIMIT", "Backup must contain data")
	}
	return cw.n, nil
}

// RestoreFrom streams a native snapshot of any size into an approved target resource.
func (m *Manager) RestoreFrom(ctx context.Context, name string, src io.Reader, size int64, operation model.ResourceContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if operation.OperationID == "" {
		return model.Err("APPROVAL_REQUIRED", "Restore requires an accepted approved operation")
	}
	if size <= 0 {
		return model.Err("BACKUP_LIMIT", "Backup must contain data")
	}
	item, err := m.find(name)
	if err != nil {
		return err
	}
	c := operation.Credentials
	if err = validateCredentials(item.Type, c); err != nil {
		return err
	}
	current, err := m.inspect(ctx, name)
	if err != nil {
		return err
	}
	if err = m.restoreEngineStream(ctx, item, current.ID, current.State.Running, src, size, c); err != nil {
		return err
	}
	return m.ready(ctx, item.Spec, c)
}

func (m *Manager) backupEngineStream(ctx context.Context, item record, c model.ResourceCredentials, dst io.Writer) (err error) {
	switch item.Type {
	case "postgres":
		return m.executeStream(ctx, item.Name, []string{"pg_dump", "-h", "127.0.0.1", "-U", c.Username, "-d", c.Database, "--format=custom", "--no-owner", "--no-acl"}, authEnv(item.Type, c), dst)
	case "redis":
		current, inspectErr := m.inspect(ctx, item.Name)
		if inspectErr != nil {
			return inspectErr
		}
		file := "/tmp/hostlier-backup.rdb"
		if _, err = m.execute(ctx, item.Name, []string{"redis-cli", "--user", c.Username, "--rdb", file}, authEnv(item.Type, c)); err == nil {
			err = m.downloadArchiveStream(ctx, current.ID, file, "hostlier-backup.rdb", dst)
		}
		_, _ = m.execute(context.Background(), item.Name, []string{"rm", "-f", file}, nil)
		return err
	case "neo4j":
		current, inspectErr := m.inspect(ctx, item.Name)
		if inspectErr != nil {
			return inspectErr
		}
		if current.State.Running {
			if _, err = m.api(ctx, "POST", "/containers/"+current.ID+"/stop?t=30", nil, nil); err != nil {
				return err
			}
			defer func() {
				restartErr := m.restartAfterMaintenance(item.Name, item.Spec, c)
				if err == nil {
					err = restartErr
				}
			}()
		}
		return m.helperStream(ctx, item, []string{"neo4j-admin"}, []string{"database", "dump", "neo4j", "--to-path=/tmp"}, nil, 0, "", 7474, "neo4j.dump", dst)
	default:
		return model.Err("BACKUP_UNSUPPORTED", "Unsupported backup engine")
	}
}

func (m *Manager) restoreEngineStream(ctx context.Context, item record, id string, running bool, src io.Reader, size int64, c model.ResourceCredentials) (err error) {
	switch item.Type {
	case "postgres":
		file := "hostlier-restore.dump"
		if err = m.uploadStream(ctx, id, "/tmp", file, src, size, 0); err != nil {
			return err
		}
		defer m.execute(context.Background(), item.Name, []string{"rm", "-f", "/tmp/" + file}, nil)
		return m.executeStream(ctx, item.Name, []string{"pg_restore", "-h", "127.0.0.1", "-U", c.Username, "-d", c.Database, "--clean", "--if-exists", "--no-owner", "--no-acl", "--exit-on-error", "/tmp/" + file}, authEnv(item.Type, c), io.Discard)
	case "redis", "neo4j":
		return m.restoreOfflineStream(ctx, item, id, running, src, size, c)
	default:
		return model.Err("RESTORE_UNSUPPORTED", "Unsupported restore engine")
	}
}

func (m *Manager) restoreOfflineStream(ctx context.Context, item record, id string, running bool, src io.Reader, size int64, c model.ResourceCredentials) (err error) {
	if running {
		if _, err = m.api(ctx, "POST", "/containers/"+id+"/stop?t=30", nil, nil); err != nil {
			return err
		}
	}
	if item.Type == "neo4j" {
		err = m.helperStream(ctx, item, []string{"neo4j-admin"}, []string{"database", "load", "neo4j", "--from-path=/tmp", "--overwrite-destination=true"}, src, size, "neo4j.dump", 7474, "", nil)
		if err == nil && model.ApprovedDatabaseImage("neo4j", item.Spec.Image) {
			_, err = m.helper(ctx, item, []string{"neo4j-admin"}, []string{"database", "migrate", "neo4j"}, nil, "", 7474, "")
		}
	} else {
		err = m.helperStream(ctx, item, []string{"/bin/sh", "-c"}, []string{"rm -rf /data/appendonlydir /data/dump.rdb && cp /tmp/restore.rdb /data/dump.rdb && chown 999:999 /data/dump.rdb"}, src, size, "restore.rdb", 0, "", nil)
		if err == nil {
			err = m.upload(ctx, id, "/tmp", "hostlier-redis.conf", []byte(redisConfig(c, false)), 999)
		}
	}
	if err != nil {
		return err
	}
	if _, err = m.api(ctx, "POST", "/containers/"+id+"/start", nil, nil); err != nil {
		return err
	}
	if err = m.ready(ctx, item.Spec, c); err != nil {
		return err
	}
	if item.Type == "redis" {
		return m.restoreRedisPersistence(ctx, item, id, c)
	}
	return nil
}

func (m *Manager) apiStream(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := m.streamHTTP
	if client == nil {
		client = m.http
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, model.Err("RESOURCE_RUNTIME", "Resource runtime unavailable")
	}
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, model.Err(fmt.Sprintf("HTTP_%d", resp.StatusCode), fmt.Sprintf("Resource runtime request failed (%d)", resp.StatusCode))
	}
	return resp, nil
}

func (m *Manager) executeStream(ctx context.Context, name string, command, env []string, dst io.Writer) error {
	current, err := m.inspect(ctx, name)
	if err != nil {
		return err
	}
	var created struct {
		ID string `json:"Id"`
	}
	if _, err = m.api(ctx, "POST", "/containers/"+current.ID+"/exec", map[string]any{"AttachStdout": true, "AttachStderr": true, "Tty": false, "Cmd": command, "Env": env}, &created); err != nil {
		return err
	}
	startBody, _ := json.Marshal(map[string]any{"Detach": false, "Tty": false})
	resp, err := m.apiStream(ctx, "POST", "/exec/"+created.ID+"/start", bytes.NewReader(startBody), "application/json")
	if err != nil {
		return err
	}
	demuxErr := demultiplexStream(resp.Body, dst)
	resp.Body.Close()
	if demuxErr != nil {
		return demuxErr
	}
	var status struct{ ExitCode int }
	if _, err = m.api(ctx, "GET", "/exec/"+created.ID+"/json", nil, &status); err != nil {
		return err
	}
	if status.ExitCode != 0 {
		return model.Err("RESOURCE_PROTOCOL", "Authenticated resource operation failed")
	}
	return nil
}

func (m *Manager) uploadStream(ctx context.Context, id, destDir, name string, src io.Reader, size int64, uid int) error {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Uid: uid, Gid: uid, Size: size, ModTime: time.Unix(0, 0)}); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if n, err := io.Copy(tw, io.LimitReader(src, size)); err != nil {
			_ = pw.CloseWithError(err)
			return
		} else if n != size {
			_ = pw.CloseWithError(errors.New("backup stream truncated before expected size"))
			return
		}
		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()
	resp, err := m.apiStream(ctx, "PUT", "/containers/"+id+"/archive?path="+url.QueryEscape(destDir), pr, "application/x-tar")
	if err != nil {
		_ = pr.CloseWithError(err)
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return nil
}

func (m *Manager) downloadArchiveStream(ctx context.Context, id, containerPath, expectedName string, dst io.Writer) error {
	resp, err := m.apiStream(ctx, "GET", "/containers/"+id+"/archive?path="+url.QueryEscape(containerPath), nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	tr := tar.NewReader(resp.Body)
	header, err := tr.Next()
	if err != nil || header.Name != expectedName || header.Size <= 0 {
		return model.Err("RESOURCE_BACKUP", "Invalid offline dump archive")
	}
	n, err := io.Copy(dst, tr)
	if err != nil || n != header.Size {
		return model.Err("RESOURCE_BACKUP", "Truncated offline dump archive")
	}
	return nil
}

func (m *Manager) helperStream(ctx context.Context, item record, entrypoint, command []string, src io.Reader, size int64, inputName string, uid int, outputFile string, dst io.Writer) error {
	name := m.container(item.Name) + "-maintenance"
	if err := m.removeMaintenanceContainer(ctx, name, item.Name); err != nil {
		return err
	}
	var created struct {
		ID string `json:"Id"`
	}
	body := map[string]any{"Image": item.Spec.Image, "Hostname": "localhost", "Labels": m.labels(item.Name), "Entrypoint": entrypoint, "Cmd": command, "User": fmt.Sprintf("%d:%d", uid, uid), "HostConfig": map[string]any{"NetworkMode": "none", "Mounts": []any{map[string]string{"Type": "volume", "Source": item.Volume, "Target": "/data"}}}}
	if _, err := m.api(ctx, "POST", "/containers/create?name="+name, body, &created); err != nil {
		return err
	}
	defer m.api(context.Background(), "DELETE", "/containers/"+created.ID+"?force=true", nil, nil)
	if src != nil {
		if err := m.uploadStream(ctx, created.ID, "/tmp", inputName, src, size, uid); err != nil {
			return err
		}
	}
	if _, err := m.api(ctx, "POST", "/containers/"+created.ID+"/start", nil, nil); err != nil {
		return err
	}
	var status struct{ StatusCode int }
	resp, err := m.apiStream(ctx, "POST", "/containers/"+created.ID+"/wait?condition=not-running", nil, "")
	if err != nil {
		return err
	}
	waitErr := json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if waitErr != nil {
		return model.Err("RESOURCE_RESPONSE", "Invalid Docker resource response")
	}
	if status.StatusCode != 0 {
		if m.options.OnDiagnostic != nil {
			if logs, logErr := m.api(ctx, "GET", "/containers/"+created.ID+"/logs?stdout=true&stderr=true", nil, nil); logErr == nil {
				stdout, stderr, _ := demultiplex(logs)
				m.options.OnDiagnostic(string(stdout) + string(stderr))
			}
		}
		return model.Err("RESOURCE_BACKUP", "Offline resource maintenance failed")
	}
	if outputFile != "" && dst != nil {
		return m.downloadArchiveStream(ctx, created.ID, "/tmp/"+outputFile, outputFile, dst)
	}
	return nil
}

// demultiplexStream decodes Docker's 8-byte multiplexed frame header stream into stdout
// with constant memory, falling back to raw bytes when the stream is unframed.
func demultiplexStream(r io.Reader, stdout io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	peek, err := br.Peek(8)
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(peek) > 0 {
				_, copyErr := io.Copy(stdout, br)
				return copyErr
			}
			return nil
		}
		return model.Err("RESOURCE_OUTPUT", "Truncated engine output")
	}
	if peek[0] > 2 || peek[1] != 0 || peek[2] != 0 || peek[3] != 0 {
		_, copyErr := io.Copy(stdout, br)
		return copyErr
	}
	var header [8]byte
	for {
		n, readErr := io.ReadFull(br, header[:])
		if errors.Is(readErr, io.EOF) && n == 0 {
			return nil
		}
		if readErr != nil {
			return model.Err("RESOURCE_OUTPUT", "Truncated engine output")
		}
		if header[0] > 2 || header[1] != 0 {
			return model.Err("RESOURCE_OUTPUT", "Invalid engine output")
		}
		frameSize := int64(binary.BigEndian.Uint32(header[4:8]))
		target := stdout
		if header[0] == 2 {
			target = io.Discard
		}
		copied, copyErr := io.CopyN(target, br, frameSize)
		if copyErr != nil || copied != frameSize {
			return model.Err("RESOURCE_OUTPUT", "Truncated engine output")
		}
	}
}
