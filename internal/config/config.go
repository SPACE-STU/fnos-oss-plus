package config

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func bytesTrimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

type Config struct {
	ListenHost     string `json:"listen_host"`
	Port           int    `json:"port"`
	SocketPath     string `json:"socket_path"`
	SocketGroup    string `json:"socket_group"`
	GatewayPrefix  string `json:"gateway_prefix"`
	DataDir        string `json:"data_dir"`
	Region         string `json:"region"`
	PublicEndpoint string `json:"public_endpoint"`
	// DownloadURL is the external installer download page linked from the
	// public landing page. Empty keeps the project Releases page.
	DownloadURL   string `json:"download_url"`
	LogLevel      string `json:"log_level"`
	MaxUploadSize int64  `json:"max_upload_size"`
	DevMode       bool   `json:"dev_mode"`

	// AdminListen enables the management console on a TCP address (Docker and
	// standalone deployments). Empty keeps the fnOS gateway-only setup.
	AdminListen string `json:"admin_listen"`
	// AuthMode controls how the console authenticates callers:
	// auto (gateway headers from trusted sources + local password login),
	// gateway (fnOS gateway headers only), local (password login only),
	// proxy (gateway headers from trusted proxies, no local login).
	AuthMode string `json:"auth_mode"`
	// AdminPath is the URL prefix of the management console when served over
	// HTTP(S). The public marketing site stays at the server root.
	AdminPath      string   `json:"admin_path"`
	AdminUser      string   `json:"admin_user"`
	AdminPassword  string   `json:"admin_password,omitempty"`
	TrustedProxies []string `json:"trusted_proxies,omitempty"`
	// WebDAVListen enables an optional WebDAV gateway (S3 API keys as HTTP
	// Basic credentials). Empty disables it.
	WebDAVListen string `json:"webdav_listen"`
	// SwiftListen enables an optional OpenStack Swift gateway on TCP.
	SwiftListen string `json:"swift_listen"`
	// FTPListen enables an optional FTP gateway on TCP.
	FTPListen string `json:"ftp_listen"`
	// SFTPListen enables an optional SFTP (SSH) gateway on TCP.
	SFTPListen string `json:"sftp_listen"`
	// ShardListen enables the Reed-Solomon erasure shard endpoint used by peer
	// nodes of a multi-node deployment (empty disables it).
	ShardListen string `json:"shard_listen"`
	// FTPPasvAddr is the IPv4 address advertised in FTP PASV replies.
	FTPPasvAddr string `json:"ftp_pasv_addr"`
	// FTPPasvPorts is an optional "min-max" passive port range for FTP.
	FTPPasvPorts string `json:"ftp_pasv_ports"`
}

func Default() Config {
	return Config{
		ListenHost:    "0.0.0.0",
		Port:          9100,
		SocketGroup:   "www-data",
		GatewayPrefix: "/app/fnos-oss",
		DataDir:       "./data",
		Region:        "us-east-1",
		LogLevel:      "info",
		AuthMode:      "auto",
		AdminPath:     DefaultAdminPath,
		AdminUser:     "admin",
		DownloadURL:   DefaultDownloadURL,
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return cfg, err
			}
		} else if err := json.Unmarshal(bytesTrimBOM(raw), &cfg); err != nil {
			return cfg, err
		}
	}
	applyEnv(&cfg)
	cfg.DownloadURL = strings.TrimSpace(cfg.DownloadURL)
	if cfg.DownloadURL == "" {
		cfg.DownloadURL = DefaultDownloadURL
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		cfg.Port = 9100
	}
	switch strings.ToLower(cfg.AuthMode) {
	case "gateway", "local", "proxy", "auto":
		cfg.AuthMode = strings.ToLower(cfg.AuthMode)
	default:
		cfg.AuthMode = "auto"
	}
	if cfg.AdminUser == "" {
		cfg.AdminUser = "admin"
	}
	for i, v := range cfg.TrustedProxies {
		cfg.TrustedProxies[i] = strings.TrimSpace(v)
	}
	cfg.GatewayPrefix = "/" + strings.Trim(cfg.GatewayPrefix, "/")
	cfg.AdminPath = NormalizeAdminPath(cfg.AdminPath)
	return cfg, nil
}

// DefaultAdminPath keeps the management console off the public landing page.
const DefaultAdminPath = "/console"

// DefaultDownloadURL is the fallback install package destination shown on
// the public landing page when no download_url is configured.
const DefaultDownloadURL = "https://github.com/SPACE-STU/fnos-oss-plus/releases/latest"

// NormalizeAdminPath returns a clean absolute console path such as /console.
func NormalizeAdminPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return DefaultAdminPath
	}
	p = "/" + strings.Trim(p, "/")
	if p == "/" {
		return DefaultAdminPath
	}
	return p
}

// ConsolePath is the normalized management console path for this config.
func (c Config) ConsolePath() string { return NormalizeAdminPath(c.AdminPath) }

func applyEnv(cfg *Config) {
	if v := os.Getenv("OSS_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Port = n
		}
	}
	if v := os.Getenv("OSS_SOCKET"); v != "" {
		cfg.SocketPath = v
	}
	if v := os.Getenv("OSS_SOCKET_GROUP"); v != "" {
		cfg.SocketGroup = v
	}
	if v := os.Getenv("OSS_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("OSS_GATEWAY_PREFIX"); v != "" {
		cfg.GatewayPrefix = v
	}
	if v := os.Getenv("OSS_SWIFT_LISTEN"); v != "" {
		cfg.SwiftListen = v
	}
	if v := os.Getenv("OSS_FTP_LISTEN"); v != "" {
		cfg.FTPListen = v
	}
	if v := os.Getenv("OSS_SFTP_LISTEN"); v != "" {
		cfg.SFTPListen = v
	}
	if v := os.Getenv("OSS_FTP_PASV_ADDR"); v != "" {
		cfg.FTPPasvAddr = v
	}
	if v := os.Getenv("OSS_FTP_PASV_PORTS"); v != "" {
		cfg.FTPPasvPorts = v
	}
	if v := os.Getenv("OSS_WEBDAV_LISTEN"); v != "" {
		cfg.WebDAVListen = v
	}
	if v := os.Getenv("OSS_SHARD_LISTEN"); v != "" {
		cfg.ShardListen = v
	}
	if v := os.Getenv("OSS_REGION"); v != "" {
		cfg.Region = v
	}
	if v := os.Getenv("OSS_LOG_LEVEL"); v != "" {
		cfg.LogLevel = v
	}
	if v := os.Getenv("OSS_DEV"); v == "1" || strings.EqualFold(v, "true") {
		cfg.DevMode = true
	}
	if v := os.Getenv("OSS_ADMIN_LISTEN"); v != "" {
		cfg.AdminListen = v
	}
	if v := os.Getenv("OSS_AUTH_MODE"); v != "" {
		cfg.AuthMode = v
	}
	if v := os.Getenv("OSS_ADMIN_PATH"); v != "" {
		cfg.AdminPath = v
	}
	if v := os.Getenv("OSS_ADMIN_USER"); v != "" {
		cfg.AdminUser = v
	}
	if v := os.Getenv("OSS_ADMIN_PASSWORD"); v != "" {
		cfg.AdminPassword = v
	}
	if v := os.Getenv("OSS_DOWNLOAD_URL"); v != "" {
		cfg.DownloadURL = v
	}
	if v := os.Getenv("OSS_TRUSTED_PROXIES"); v != "" {
		cfg.TrustedProxies = strings.Split(v, ",")
	}
}

// ConfigPath returns the config file location used by the fnOS package scripts.
func ConfigPath() string {
	if v := os.Getenv("TRIM_PKGETC"); v != "" {
		return filepath.Join(v, "oss.json")
	}
	return "oss.json"
}
