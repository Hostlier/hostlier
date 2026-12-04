package resources

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"strings"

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

// BackupTo streams an engine-native Kubernetes snapshot directly to dst without the 64 MiB limit.
func (m *K3sManager) BackupTo(ctx context.Context, name string, operation model.ResourceContext, dst io.Writer) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, e := m.find(name)
	if e != nil {
		return 0, e
	}
	c := operation.Credentials
	if e = validateCredentials(item.Type, c); e != nil {
		return 0, e
	}
	cw := &countingWriter{w: dst}
	if err := m.backupEngineStream(ctx, item, c, cw); err != nil {
		return 0, err
	}
	if cw.n == 0 {
		return 0, model.Err("BACKUP_LIMIT", "Backup must contain data")
	}
	return cw.n, nil
}

// RestoreFrom streams a native Kubernetes snapshot of any size into an approved target.
func (m *K3sManager) RestoreFrom(ctx context.Context, name string, src io.Reader, size int64, operation model.ResourceContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if operation.OperationID == "" {
		return model.Err("APPROVAL_REQUIRED", "Restore requires an accepted approved operation")
	}
	if size <= 0 {
		return model.Err("BACKUP_LIMIT", "Backup must contain data")
	}
	item, e := m.find(name)
	if e != nil {
		return e
	}
	c := operation.Credentials
	if e = validateCredentials(item.Type, c); e != nil {
		return e
	}
	var err error
	switch item.Type {
	case "postgres":
		stdin := io.MultiReader(strings.NewReader(c.Password+"\n"), src)
		err = m.engineExecStream(ctx, item, `IFS= read -r PGPASSWORD; export PGPASSWORD; exec pg_restore -h 127.0.0.1 -U hostlier -d app --clean --if-exists --no-owner --no-acl --exit-on-error`, stdin, io.Discard)
	case "neo4j":
		err = m.restoreNeo4jStream(ctx, item, src, c)
	case "redis":
		err = m.restoreRedisStream(ctx, item, src, c)
	default:
		return model.Err("RESTORE_UNSUPPORTED", "Unsupported resource restore")
	}
	if err != nil {
		return err
	}
	return m.ready(ctx, item, c)
}

func (m *K3sManager) runStream(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fixed := append([]string{"kubectl", "--kubeconfig=" + m.options.Kubeconfig, "--context=default"}, args...)
	if m.options.KubeRun != nil {
		var inBytes []byte
		if stdin != nil {
			var err error
			inBytes, err = io.ReadAll(stdin)
			if err != nil {
				return err
			}
		}
		out, err := m.options.KubeRun(ctx, fixed, inBytes)
		if err != nil {
			return err
		}
		if stdout != nil {
			_, err = stdout.Write(out)
		}
		return err
	}
	cmd := exec.CommandContext(ctx, m.options.K3sCommand, fixed...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "KUBECTL_KUBERC=false"}
	if stdin != nil {
		cmd.Stdin = stdin
	} else {
		cmd.Stdin = bytes.NewReader(nil)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	} else {
		cmd.Stdout = io.Discard
	}
	diagnostic := &kubeOutputLimit{limit: 65536, kill: func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}}
	cmd.Stderr = diagnostic
	if err := cmd.Run(); err != nil {
		if m.options.OnDiagnostic != nil {
			m.options.OnDiagnostic(strings.Join(args, " ") + ": " + diagnostic.buffer.String())
		}
		return model.Err("RESOURCE_KUBERNETES", "Kubernetes resource operation failed; inspect protected cluster diagnostics")
	}
	return nil
}

func (m *K3sManager) engineExecStream(ctx context.Context, item record, script string, stdin io.Reader, stdout io.Writer) error {
	return m.runStream(ctx, []string{"exec", "-i", "deployment/engine", "-n", item.Network, "--", "sh", "-c", script}, stdin, stdout)
}

func (m *K3sManager) helperExecStream(ctx context.Context, item record, pod, script string, stdin io.Reader, stdout io.Writer) error {
	return m.runStream(ctx, []string{"exec", "-i", "pod/" + pod, "-n", item.Network, "--", "sh", "-c", script}, stdin, stdout)
}

func (m *K3sManager) backupEngineStream(ctx context.Context, item record, c model.ResourceCredentials, dst io.Writer) error {
	switch item.Type {
	case "postgres":
		return m.engineExecStream(ctx, item, `IFS= read -r PGPASSWORD; export PGPASSWORD; exec pg_dump -h 127.0.0.1 -U hostlier -d app --format=custom --no-owner --no-acl`, strings.NewReader(c.Password+"\n"), dst)
	case "redis":
		if _, err := m.engineExec(ctx, item, `IFS= read -r REDISCLI_AUTH; export REDISCLI_AUTH; exec redis-cli --user hostlier --rdb /tmp/hostlier-backup.rdb`, []byte(c.Password+"\n")); err != nil {
			return err
		}
		err := m.engineExecStream(ctx, item, `cat /tmp/hostlier-backup.rdb`, nil, dst)
		_, _ = m.engineExec(context.Background(), item, `rm -f /tmp/hostlier-backup.rdb`, nil)
		return err
	case "neo4j":
		_, err := m.maintenance(ctx, item, c, func(helper string) ([]byte, error) {
			if _, e := m.helperExec(ctx, item, helper, `neo4j-admin database dump neo4j --to-path=/tmp`, nil); e != nil {
				return nil, e
			}
			return nil, m.helperExecStream(ctx, item, helper, `cat /tmp/neo4j.dump`, nil, dst)
		})
		return err
	default:
		return model.Err("BACKUP_UNSUPPORTED", "Unsupported engine backup")
	}
}

func (m *K3sManager) restoreRedisStream(ctx context.Context, item record, src io.Reader, c model.ResourceCredentials) (err error) {
	if err = m.redisSecret(ctx, item, c, false); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = m.redisSecret(context.Background(), item, c, true)
		}
	}()
	_, err = m.maintenance(ctx, item, c, func(helper string) ([]byte, error) {
		if e := m.helperExecStream(ctx, item, helper, `cat > /tmp/restore.rdb`, src, io.Discard); e != nil {
			return nil, e
		}
		return m.helperExec(ctx, item, helper, `redis-check-rdb /tmp/restore.rdb >/dev/null && rm -rf /data/appendonlydir /data/dump.rdb && cp /tmp/restore.rdb /data/dump.rdb && chown 999:999 /data/dump.rdb`, nil)
	})
	if err == nil {
		if err = m.redisPersistence(ctx, item, c); err == nil {
			err = m.redisSecret(ctx, item, c, true)
		}
	}
	return err
}

func (m *K3sManager) restoreNeo4jStream(ctx context.Context, item record, src io.Reader, c model.ResourceCredentials) error {
	_, err := m.maintenance(ctx, item, c, func(helper string) ([]byte, error) {
		if e := m.helperExecStream(ctx, item, helper, `cat > /tmp/neo4j.dump`, src, io.Discard); e != nil {
			return nil, e
		}
		return m.helperExec(ctx, item, helper, `neo4j-admin database load neo4j --from-path=/tmp --overwrite-destination=true`, nil)
	})
	return err
}
