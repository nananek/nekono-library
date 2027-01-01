package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nananek/nekono-library/server/internal/api"
	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/events"
	"github.com/nananek/nekono-library/server/internal/jobs"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hash-password":
			if err := runHashPassword(); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		case "drop-privs":
			if err := runDropPrivs(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		case "auth":
			if len(os.Args) > 2 && os.Args[2] == "clear-passkeys" {
				if err := runClearPasskeys(); err != nil {
					fmt.Fprintln(os.Stderr, "error:", err)
					os.Exit(1)
				}
				return
			}
			fmt.Fprintln(os.Stderr, "usage: library-server auth clear-passkeys")
			os.Exit(2)
		case "help", "-h", "--help":
			fmt.Println("usage: library-server [hash-password | auth clear-passkeys]")
			return
		}
	}
	if err := runServer(); err != nil {
		log.Fatal(err)
	}
}

type dropPrivsPlan struct {
	drop bool
	uid  int
	gid  int
	dirs []string
	cmd  []string
}

func planDropPrivs(euid int, args []string) (dropPrivsPlan, error) {
	if len(args) < 3 || args[1] != "--" {
		return dropPrivsPlan{}, errors.New("usage: library-server drop-privs uid:gid -- command [args...]")
	}
	plan := dropPrivsPlan{cmd: args[2:]}
	if euid != 0 {
		return plan, nil
	}
	parts := strings.SplitN(args[0], ":", 2)
	if len(parts) != 2 {
		return dropPrivsPlan{}, errors.New("expected uid:gid")
	}
	uid, err := strconv.Atoi(parts[0])
	if err != nil {
		return dropPrivsPlan{}, err
	}
	gid, err := strconv.Atoi(parts[1])
	if err != nil {
		return dropPrivsPlan{}, err
	}
	dirs := []string{"/run/library", "/var/cache/library"}
	if d := os.Getenv("LISTEN_UDS"); d != "" {
		dirs = append(dirs, filepath.Dir(d))
	}
	if d := os.Getenv("LIBRARY_CACHE"); d != "" {
		dirs = append(dirs, d)
	}
	plan.drop = true
	plan.uid = uid
	plan.gid = gid
	plan.dirs = dirs
	return plan, nil
}

// runDropPrivs adjusts volume directory ownership and execs the command with
// the given uid:gid. When already running as non-root it skips privilege
// changes and executes the command directly.
func runDropPrivs(args []string) error {
	plan, err := planDropPrivs(os.Geteuid(), args)
	if err != nil {
		return err
	}
	if plan.drop {
		for _, d := range plan.dirs {
			if d == "" || d == "." || d == "/" {
				continue
			}
			_ = os.MkdirAll(d, 0o775)
			_ = os.Chown(d, plan.uid, plan.gid)
			_ = os.Chmod(d, 0o775)
		}
		groups, err := syscall.Getgroups()
		if err != nil {
			groups = nil
		}
		groups = appendUniqueGroup(groups, plan.gid)
		if err := syscall.Setgroups(groups); err != nil {
			return err
		}
		if err := syscall.Setgid(plan.gid); err != nil {
			return err
		}
		if err := syscall.Setuid(plan.uid); err != nil {
			return err
		}
	}
	return syscall.Exec(plan.cmd[0], plan.cmd, os.Environ())
}

func appendUniqueGroup(groups []int, gid int) []int {
	for _, g := range groups {
		if g == gid {
			return groups
		}
	}
	return append(groups, gid)
}

func runHashPassword() error {
	return hashPassword(os.Stdin, os.Stdout)
}

func hashPassword(r io.Reader, w io.Writer) error {
	reader := bufio.NewReader(r)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return errors.New("read password from stdin")
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return errors.New("password must not be empty")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, hash)
	return err
}

func runClearPasskeys() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, cfg.DatabaseDSN)
	if err != nil {
		return err
	}
	defer store.Close()
	svc, err := auth.NewService(store, auth.Config{
		Username: cfg.Username, PasswordHash: cfg.PasswordHash,
		RPID: cfg.RPID, Origin: cfg.Origin,
	})
	if err != nil {
		return err
	}
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	if err := svc.EnsureOwner(ctx); err != nil {
		return err
	}
	if err := svc.ClearPasskeys(ctx); err != nil {
		return err
	}
	fmt.Println("cleared all passkeys and sessions; password login is enabled again")
	return nil
}

func openStorage(ctx context.Context, cfg config.Config) (storage.BlobStore, error) {
	if strings.EqualFold(cfg.StorageBackend, "local") {
		return storage.NewLocal(cfg.StorageDir)
	}
	s3, err := storage.NewS3(cfg.S3Socket, cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket, cfg.S3AccessKey, cfg.S3SecretKey)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for i := 0; i < 30; i++ {
		if err := s3.EnsureBucket(ctx); err == nil {
			return s3, nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, fmt.Errorf("ensure bucket: %w", lastErr)
}

func runServer() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := db.Open(ctx, cfg.DatabaseDSN)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	blobs, err := openStorage(ctx, cfg)
	if err != nil {
		return fmt.Errorf("storage: %w", err)
	}
	authSvc, err := auth.NewService(store, auth.Config{
		Username: cfg.Username, PasswordHash: cfg.PasswordHash,
		RPID: cfg.RPID, Origin: cfg.Origin,
	})
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if err := authSvc.EnsureOwner(ctx); err != nil {
		return fmt.Errorf("ensure owner: %w", err)
	}
	hub := events.NewHub()
	if cfg.WorkerEnabled {
		if err := store.RecoverJobs(ctx); err != nil {
			log.Printf("worker: recover jobs: %q", err)
		}
		for i := 0; i < cfg.WorkerCount; i++ {
			worker := jobs.NewWorker(store, blobs, cfg.CacheDir, hub)
			worker.Start(ctx)
		}
	}
	srv := api.New(api.Options{
		Config: cfg, Store: store, Auth: authSvc, Blobs: blobs,
		Searcher: search.NewPG(store.Pool()), Hub: hub,
	})
	if err := os.MkdirAll(cfg.CacheDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dirOf(cfg.ListenUDS), 0o750); err != nil {
		return err
	}
	if err := removeStaleSocket(cfg.ListenUDS); err != nil {
		return err
	}
	ln, err := net.Listen("unix", cfg.ListenUDS)
	if err != nil {
		return fmt.Errorf("listen unix: %w", err)
	}
	_ = os.Chmod(cfg.ListenUDS, 0o660)
	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("library-server listening on unix:%s", cfg.ListenUDS)
		errCh <- httpServer.Serve(ln)
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		_ = os.Remove(cfg.ListenUDS)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func dirOf(path string) string {
	i := strings.LastIndex(path, "/")
	if i <= 0 {
		return "."
	}
	return path[:i]
}

func removeStaleSocket(path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("listen path %s exists and is not a socket", path)
	}
	return os.Remove(path)
}
