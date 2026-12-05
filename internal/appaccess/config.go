package appaccess

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"hostlier/internal/emailauth"
)

// DefaultConfigPath is read on installed controllers when no explicit path is configured.
const DefaultConfigPath = "/etc/hostlier/app-access.yaml"

// Bounds keep operator-chosen lifetimes within ranges where codes stay guess-resistant
// and links or sessions cannot become effectively permanent.
const (
	minCodeTTL, maxCodeTTL    = time.Minute, time.Hour
	minLinkTTL, maxLinkTTL    = time.Hour, 30 * 24 * time.Hour
	minSession, maxSession    = 5 * time.Minute, 720 * time.Hour
	minAttempts, maxAttempts  = 1, 10
	maxProductNameLength      = 64
	defaultSessionTTL         = 168 * time.Hour
	appAccessConfigLimitBytes = 65536
)

// fileConfig is the on-disk shape of app-access.yaml.
type fileConfig struct {
	Email    emailauth.Delivery `yaml:"email"`
	Defaults struct {
		SessionTTL    string `yaml:"sessionTTL"`
		CodeTTL       string `yaml:"codeTTL"`
		CodeAttempts  int    `yaml:"codeAttempts"`
		InviteLinkTTL string `yaml:"inviteLinkTTL"`
	} `yaml:"defaults"`
	Branding struct {
		ProductName string `yaml:"productName"`
	} `yaml:"branding"`
}

// Settings is the validated controller-wide app access configuration.
type Settings struct {
	Sender       emailauth.Sender
	SessionTTL   time.Duration
	CodeTTL      time.Duration
	CodeAttempts int
	LinkTTL      time.Duration
	ProductName  string
}

// DefaultSettings returns the built-in defaults with no sender.
func DefaultSettings() Settings {
	return Settings{SessionTTL: defaultSessionTTL, CodeTTL: CodeTTL, CodeAttempts: MaxCodeAttempts, LinkTTL: LinkTTL}
}

// LoadSettings reads app-access.yaml. A missing file returns (nil, nil) so callers can fall back;
// any other problem is an error, never a silent default.
func LoadSettings(path string) (*Settings, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	data, err := emailauth.PrivateFile(path, appAccessConfigLimitBytes)
	if err != nil {
		return nil, fmt.Errorf("app access configuration %s: %w", path, err)
	}
	var cfg fileConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid app access configuration %s", path)
	}
	settings, err := cfg.settings()
	if err != nil {
		return nil, fmt.Errorf("app access configuration %s: %w", path, err)
	}
	if cfg.Email.Provider == "" {
		return nil, fmt.Errorf("app access configuration %s: email.provider is required (smtp, resend or plunk)", path)
	}
	sender, err := cfg.Email.Sender(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("app access configuration %s: %w", path, err)
	}
	settings.Sender = sender
	return &settings, nil
}

func (c fileConfig) settings() (Settings, error) {
	s := DefaultSettings()
	var err error
	if s.SessionTTL, err = duration("defaults.sessionTTL", c.Defaults.SessionTTL, s.SessionTTL, minSession, maxSession); err != nil {
		return s, err
	}
	if s.CodeTTL, err = duration("defaults.codeTTL", c.Defaults.CodeTTL, s.CodeTTL, minCodeTTL, maxCodeTTL); err != nil {
		return s, err
	}
	if s.LinkTTL, err = duration("defaults.inviteLinkTTL", c.Defaults.InviteLinkTTL, s.LinkTTL, minLinkTTL, maxLinkTTL); err != nil {
		return s, err
	}
	if c.Defaults.CodeAttempts != 0 {
		if c.Defaults.CodeAttempts < minAttempts || c.Defaults.CodeAttempts > maxAttempts {
			return s, fmt.Errorf("defaults.codeAttempts must be between %d and %d", minAttempts, maxAttempts)
		}
		s.CodeAttempts = c.Defaults.CodeAttempts
	}
	name := strings.TrimSpace(c.Branding.ProductName)
	if len(name) > maxProductNameLength || strings.ContainsAny(name, "\r\n<>") {
		return s, fmt.Errorf("branding.productName must be at most %d characters without line breaks or angle brackets", maxProductNameLength)
	}
	s.ProductName = name
	return s, nil
}

func duration(field, raw string, fallback, min, max time.Duration) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || value < min || value > max {
		return 0, fmt.Errorf("%s must be a duration between %s and %s", field, min, max)
	}
	return value, nil
}
