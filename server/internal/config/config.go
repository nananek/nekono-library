package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/nananek/nekono-library/server/internal/auth"
)

type Config struct {
	ListenUDS      string
	DatabaseDSN    string
	CacheDir       string
	StorageBackend string
	StorageDir     string
	S3Socket       string
	S3Endpoint     string
	S3Region       string
	S3Bucket       string
	S3AccessKey    string
	S3SecretKey    string
	RPID           string
	Origin         string
	Username       string
	PasswordHash   string
	DevStaticDir   string
	AppVersion     string
	WorkerEnabled  bool
	WorkerCount    int
}

func Load() (Config, error) {
	c := Config{
		ListenUDS:      getenv("LISTEN_UDS", "/run/library/app.sock"),
		DatabaseDSN:    getenv("DATABASE_DSN", "host=/var/run/postgresql user=library dbname=library sslmode=disable"),
		CacheDir:       getenv("LIBRARY_CACHE", "/var/cache/library"),
		StorageBackend: getenv("LIBRARY_STORAGE_BACKEND", "s3"),
		StorageDir:     getenv("LIBRARY_STORAGE_DIR", "/var/lib/library-storage"),
		S3Socket:       getenv("S3_SOCKET", "/run/storage/s3.sock"),
		S3Endpoint:     getenv("S3_ENDPOINT", "http://storage"),
		S3Region:       getenv("S3_REGION", "library"),
		S3Bucket:       getenv("S3_BUCKET", "library"),
		S3AccessKey:    os.Getenv("S3_ACCESS_KEY"),
		S3SecretKey:    os.Getenv("S3_SECRET_KEY"),
		RPID:           os.Getenv("LIBRARY_RP_ID"),
		Origin:         os.Getenv("LIBRARY_ORIGIN"),
		Username:       os.Getenv("LIBRARY_USERNAME"),
		PasswordHash:   os.Getenv("LIBRARY_PASSWORD_HASH"),
		DevStaticDir:   os.Getenv("LIBRARY_STATIC_DIR"),
		AppVersion:     getenv("APP_VERSION", "dev"),
		WorkerEnabled:  getenv("LIBRARY_WORKERS", "true") != "false",
	}
	c.WorkerCount = 1
	if v := os.Getenv("LIBRARY_WORKER_COUNT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("invalid LIBRARY_WORKER_COUNT: %q", v)
		}
		c.WorkerCount = n
	}
	if c.RPID == "" {
		c.RPID = "localhost"
	}
	if c.Origin == "" {
		c.Origin = "https://" + c.RPID
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	return c, nil
}

func (c Config) Validate() error {
	var missing []string
	if strings.TrimSpace(c.Username) == "" {
		missing = append(missing, "LIBRARY_USERNAME")
	}
	if strings.TrimSpace(c.PasswordHash) == "" {
		missing = append(missing, "LIBRARY_PASSWORD_HASH")
	}
	if len(missing) > 0 {
		return errors.New("missing required environment variables: " + strings.Join(missing, ", "))
	}
	if err := auth.ValidatePasswordHash(c.PasswordHash); err != nil {
		return fmt.Errorf("LIBRARY_PASSWORD_HASH is not a valid Argon2id PHC string: %w", err)
	}
	return nil
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
