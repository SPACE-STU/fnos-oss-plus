package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"fnososs/internal/admin"
	"fnososs/internal/config"
	"fnososs/internal/fnos"
	"fnososs/internal/ftp"
	"fnososs/internal/logs"
	"fnososs/internal/observability"
	"fnososs/internal/restore"
	"fnososs/internal/s3"
	"fnososs/internal/sftp"
	"fnososs/internal/store"
	"fnososs/internal/swift"
	"fnososs/internal/trimapi"
	"fnososs/internal/version"
	"fnososs/internal/webdav"
)

func main() {
	var (
		configPath = flag.String("config", config.ConfigPath(), "path to oss.json")
		adminAddr  = flag.String("admin-addr", os.Getenv("OSS_ADMIN_ADDR"), "optional TCP address for the admin console (development only)")
		showVer    = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *showVer {
		fmt.Println(version.Version)
		return
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	logger, logErr := newLogger(cfg)
	slog.SetDefault(logger)
	if logErr != nil {
		logger.Warn("file logging unavailable; run log download will be empty", "error", logErr)
	}

	// A restore uploaded from the admin console is staged, then applied here
	// before bbolt opens meta.db. Failures roll back to the previous data and
	// let the service start normally.
	if applied, err := restore.Apply(cfg.DataDir); err != nil {
		logger.Error("apply staged restore", "error", err, "dataDir", cfg.DataDir)
	} else if applied {
		logger.Warn("applied staged restore from admin console", "dataDir", cfg.DataDir)
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		logger.Error("open data store", "error", err, "dataDir", cfg.DataDir)
		os.Exit(1)
	}
	defer st.Close()

	// File-bound buckets may only live below folders granted in fnOS. Merge the
	// paths injected into the environment with the scoped open API, and keep
	// only real /vol* volumes; everything else is rejected by the store.
	roots := store.AccessibleRootsFromEnv()
	rootsFallback := false
	apiCtx, apiCancel := context.WithTimeout(context.Background(), 3*time.Second)
	shared, err := trimapi.SharedFolders(apiCtx, trimapi.AppName())
	apiCancel()
	if err == nil {
		roots = append(roots, shared...)
		if err := store.SaveAllowedRootsCache(cfg.DataDir, store.FilterVolumeRoots(roots)); err != nil {
			logger.Warn("save folder authorisation cache", "error", err)
		}
	} else {
		// fnOS can drop the app's api-scope across an upgrade until the
		// administrator saves the folder permissions again. Reusing the last
		// granted set keeps file-bound buckets usable in the meantime instead of
		// making them look empty.
		cached := store.LoadAllowedRootsCache(cfg.DataDir)
		if len(cached) > 0 {
			roots = append(roots, cached...)
			rootsFallback = true
			logger.Warn("fnOS shared folder API unavailable; reusing last authorised folders",
				"error", err, "cached", len(cached))
		} else if cfg.DevMode {
			logger.Debug("fnOS shared folder API unavailable", "error", err)
		} else {
			logger.Warn("fnOS shared folder API unavailable", "error", err)
		}
	}
	st.SetAllowedRoots(store.FilterVolumeRoots(roots))
	logger.Info("authorised bucket roots", "roots", st.AllowedRoots())

	if key, created, err := st.EnsureDefaultKey(); err != nil {
		logger.Error("ensure default access key", "error", err)
	} else if created {
		logger.Info("created default access key; open the admin console to view the secret", "accessKey", key.AccessKey)
	}

	started := time.Now()
	activity := admin.NewActivity(500)
	proxyLog := admin.NewProxyLog(200)
	s3Server := &s3.Server{
		Store: st, Region: cfg.Region, Logger: logger,
		OnRequest: activity.Add,
	}
	adminServer := admin.New(st, cfg, started, activity, proxyLog)
	adminServer.RootsFallback = rootsFallback
	s3Server.Audit = adminServer.Audit

	// Local administrator bootstrap for Docker/standalone deployments. In the
	// native fnOS package the console is opened through the unified gateway and
	// no local password is needed; the credential still exists for recovery.
	if pwFile, err := adminServer.Auth.Bootstrap(); err != nil {
		logger.Error("bootstrap admin credential", "error", err)
	} else if pwFile != "" {
		logger.Warn("generated initial admin password; change it after first login", "file", pwFile)
	}
	logger.Info("admin authentication mode", "mode", adminServer.Auth.Mode())

	if *adminAddr == "" {
		*adminAddr = cfg.AdminListen
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	metrics := observability.NewMetrics()
	s3Route := func(r *http.Request) string {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			return "list-buckets"
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			return "create-upload"
		case r.Method == http.MethodPut && r.URL.Query().Has("uploadId"):
			return "upload-part"
		case r.Method == http.MethodPost && r.URL.Query().Has("uploadId"):
			return "complete-upload"
		case r.Method == http.MethodDelete && r.URL.Query().Has("uploadId"):
			return "abort-upload"
		case r.Method == http.MethodGet && r.URL.Query().Has("uploads"):
			return "list-uploads"
		case r.Method == http.MethodPost && r.URL.Query().Get("delete") != "":
			return "delete-objects"
		case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
			return "copy-object"
		case r.Method == http.MethodPut:
			return "put-object"
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			return "get-object"
		case r.Method == http.MethodDelete:
			return "delete"
		}
		return r.Method
	}
	adminRoute := func(r *http.Request) string {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(r.URL.Path, "/api/") {
			return "api"
		}
		return "static"
	}
	s3Handler := observability.Instrument(metrics, "s3", s3Server, s3Route)
	adminHandler := observability.Instrument(metrics, "admin", adminServer, adminRoute)
	adminMux := http.NewServeMux()
	observability.Register(adminMux, metrics, "admin", func() error {
		_, err := st.Stats()
		return err
	})
	adminMux.Handle("/", adminHandler)

	// Retry failed replication pushes with exponential backoff.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			if ok, failed, qerr := st.ProcessReplicationQueue(time.Now(), 50); qerr != nil {
				logger.Warn("replication queue failed", "error", qerr)
			} else if ok > 0 || failed > 0 {
				logger.Info("replication queue processed", "ok", ok, "failed", failed)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	// Expire objects in buckets with LifecycleDays configured.
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			if n, err := st.SweepLifecycle(time.Now()); err != nil {
				logger.Warn("lifecycle sweep failed", "error", err)
			} else if n > 0 {
				logger.Info("lifecycle sweep removed expired objects", "count", n)
			}
			if healed, herr := st.HealErasure(); herr != nil {
				logger.Warn("erasure heal scan failed", "error", herr)
			} else if healed > 0 {
				logger.Info("erasure heal repaired entries", "count", healed)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	errs := make(chan error, 8)
	servers := []*http.Server{}

	tcpAddr := net.JoinHostPort(cfg.ListenHost, fmt.Sprintf("%d", cfg.Port))
	ln, err := net.Listen("tcp", tcpAddr)
	if err != nil {
		logger.Error("listen for S3 traffic", "addr", tcpAddr, "error", err)
		os.Exit(1)
	}
	s3HTTP := &http.Server{
		Handler:           s3Handler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	servers = append(servers, s3HTTP)
	go func() {
		logger.Info("S3 endpoint listening", "addr", tcpAddr)
		if err := s3HTTP.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()

	if cfg.ShardListen != "" {
		hln, err := net.Listen("tcp", cfg.ShardListen)
		if err != nil {
			logger.Error("listen for erasure shard traffic", "addr", cfg.ShardListen, "error", err)
			os.Exit(1)
		}
		shardHandler := observability.Instrument(metrics, "shards", http.HandlerFunc(st.ServeShardHTTP), func(r *http.Request) string { return "shards" })
		shardHTTP := &http.Server{Handler: shardHandler, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		servers = append(servers, shardHTTP)
		go func() {
			logger.Info("erasure shard endpoint listening", "addr", cfg.ShardListen)
			if err := shardHTTP.Serve(hln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}

	if cfg.WebDAVListen != "" {
		dln, err := net.Listen("tcp", cfg.WebDAVListen)
		if err != nil {
			logger.Error("listen for WebDAV traffic", "addr", cfg.WebDAVListen, "error", err)
			os.Exit(1)
		}
		davHandler := observability.Instrument(metrics, "webdav", &webdav.Handler{Store: st, Logger: logger}, func(r *http.Request) string { return "webdav" })
		davHTTP := &http.Server{Handler: davHandler, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		servers = append(servers, davHTTP)
		go func() {
			logger.Info("WebDAV endpoint listening", "addr", cfg.WebDAVListen)
			if err := davHTTP.Serve(dln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}

	// Optional built-in HTTPS reverse proxy. It shares the S3 handler, so it is
	// an alternative entry point rather than a second storage server.
	if cfg.SwiftListen != "" {
		sln, err := net.Listen("tcp", cfg.SwiftListen)
		if err != nil {
			logger.Error("listen for Swift traffic", "addr", cfg.SwiftListen, "error", err)
			os.Exit(1)
		}
		swiftHandler := observability.Instrument(metrics, "swift", &swift.Handler{Store: st}, func(r *http.Request) string { return "swift" })
		swiftHTTP := &http.Server{Handler: swiftHandler, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		servers = append(servers, swiftHTTP)
		go func() {
			logger.Info("Swift endpoint listening", "addr", cfg.SwiftListen)
			if err := swiftHTTP.Serve(sln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}

	if cfg.FTPListen != "" {
		fln, err := net.Listen("tcp", cfg.FTPListen)
		if err != nil {
			logger.Error("listen for FTP traffic", "addr", cfg.FTPListen, "error", err)
			os.Exit(1)
		}
		ftpSrv := &ftp.Server{Store: st, Logger: logger, PassiveAddr: cfg.FTPPasvAddr, PassivePorts: cfg.FTPPasvPorts}
		go func() {
			logger.Info("FTP endpoint listening", "addr", cfg.FTPListen)
			if err := ftpSrv.Serve(fln); err != nil {
				errs <- err
			}
		}()
	}

	if cfg.SFTPListen != "" {
		sln2, err := net.Listen("tcp", cfg.SFTPListen)
		if err != nil {
			logger.Error("listen for SFTP traffic", "addr", cfg.SFTPListen, "error", err)
			os.Exit(1)
		}
		sftpSrv := &sftp.Server{Store: st, Logger: logger}
		go func() {
			logger.Info("SFTP endpoint listening", "addr", cfg.SFTPListen)
			if err := sftpSrv.Serve(sln2); err != nil {
				errs <- err
			}
		}()
	}

	if settings, err := st.Settings(); err != nil {
		logger.Warn("read settings for builtin reverse proxy", "error", err)
		proxyLog.Add("warn", "读取反向代理设置失败，未启动 HTTPS 入口", err.Error())
	} else if settings.ProxyEnabled {
		proxySrv, proxyLn, err := newBuiltinProxy(settings, fnos.DefaultStore(), s3Server, logger, proxyLog.Add)
		if err != nil {
			logger.Error("builtin reverse proxy disabled", "error", err)
			proxyLog.Add("err", "内置反向代理启动失败", err.Error())
		} else {
			servers = append(servers, proxySrv)
			go func() {
				logger.Info("builtin reverse proxy listening",
					"addr", proxyLn.Addr().String(), "domain", settings.ProxyCertDomain)
				proxyLog.Add("ok", "内置反向代理已启动",
					fmt.Sprintf("监听 %s，证书域名 %s", proxyLn.Addr().String(), settings.ProxyCertDomain))
				if err := proxySrv.Serve(proxyLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
					proxyLog.Add("err", "内置反向代理监听中断", err.Error())
					errs <- err
				}
			}()
		}
	}

	if cfg.SocketPath != "" {
		if runtime.GOOS == "windows" {
			logger.Warn("unix sockets are not supported on windows; skipping gateway socket", "path", cfg.SocketPath)
		} else {
			_ = os.Remove(cfg.SocketPath)
			if err := os.MkdirAll(dirOf(cfg.SocketPath), 0o755); err != nil {
				logger.Error("create socket directory", "error", err)
				os.Exit(1)
			}
			uln, err := listenGatewaySocket(gatewaySocketOptions{
				Path:    cfg.SocketPath,
				Group:   cfg.SocketGroup,
				DevMode: cfg.DevMode,
				Logger:  logger,
			})
			if err != nil {
				logger.Error("listen on gateway socket", "path", cfg.SocketPath, "error", err)
				os.Exit(1)
			}
			adminHTTP := &http.Server{Handler: adminMux, ReadHeaderTimeout: 30 * time.Second}
			servers = append(servers, adminHTTP)
			go func() {
				logger.Info("admin console listening on gateway socket", "path", cfg.SocketPath, "prefix", cfg.GatewayPrefix)
				if err := adminHTTP.Serve(uln); err != nil && !errors.Is(err, http.ErrServerClosed) {
					errs <- err
				}
			}()
		}
	}

	if *adminAddr != "" {
		aln, err := net.Listen("tcp", *adminAddr)
		if err != nil {
			logger.Error("listen for admin console", "addr", *adminAddr, "error", err)
			os.Exit(1)
		}
		adminHTTP := &http.Server{Handler: adminMux, ReadHeaderTimeout: 30 * time.Second}
		servers = append(servers, adminHTTP)
		go func() {
			logger.Info("admin console listening on TCP", "addr", *adminAddr)
			if err := adminHTTP.Serve(aln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}

	logger.Info("fnOS object storage started", "version", version.Version, "data", cfg.DataDir)
	select {
	case <-ctx.Done():
		logger.Info("shutting down")
	case err := <-errs:
		logger.Error("server stopped", "error", err)
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	if cfg.SocketPath != "" {
		_ = os.Remove(cfg.SocketPath)
	}
}

// newLogger writes structured logs to stderr and, when the data volume is
// writable, to a size-capped file the admin console can download. The stderr
// copy is still what the fnOS startup script captures in app.log.
func newLogger(cfg config.Config) (*slog.Logger, error) {
	var lv slog.Level
	switch strings.ToLower(cfg.LogLevel) {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	var out io.Writer = os.Stderr
	file, err := logs.Open(cfg.DataDir)
	if err != nil {
		err = fmt.Errorf("open run log: %w", err)
	} else {
		out = io.MultiWriter(os.Stderr, file)
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: lv})), err
}

func dirOf(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i > 0 {
		return p[:i]
	}
	return "."
}
