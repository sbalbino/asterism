// Package config resolves the server configuration: flag > environment > default.
package config

import (
	"flag"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Listen, DataDir, DB, TLSCert, TLSKey string
	// Auth is "open" or "key"; AuthKey is the access key ("" with open).
	Auth, AuthKey string
	// StreamListen is the address of the real-time port, or "off".
	StreamListen                                    string
	DefaultTTL, MaxTTL, OnlineWindow, SweepInterval time.Duration
	// MemorySearch is "basic" or "meilisearch"; MeiliKey is the Meilisearch
	// key ("" with basic).
	MemorySearch, MeiliURL, MeiliKey string
	// AutoArchive is how long a thread that ended stays still before it counts
	// as archived for everyone; 0 turns it off.
	AutoArchive time.Duration
	// Warnings are notices for the log (deprecated names, an ignored key).
	Warnings []string
}

// Load registers the server flags on fs, parses args and validates the result.
// Callers may register extra flags on fs before calling Load.
func Load(fs *flag.FlagSet, args []string, getenv func(string) string) (Config, error) {
	var c Config
	envErrs := map[string]error{} // flag name -> error parsing its env variable
	str := func(env, def string) string {
		if v := getenv(env); v != "" {
			return v
		}
		return def
	}
	dur := func(flagName, env, def string) time.Duration {
		d, err := time.ParseDuration(str(env, def))
		if err != nil {
			envErrs[flagName] = fmt.Errorf("%s: %w", env, err)
		}
		return d
	}
	var dataDir string
	fs.StringVar(&c.Listen, "listen", str("ASTERISM_LISTEN", ":8443"), "address to listen on")
	fs.StringVar(&dataDir, "data-dir", str("ASTERISM_DATA_DIR", "data"), "directory for the database and the TLS certificate")
	fs.StringVar(&c.DB, "db", "", "SQLite file path or PostgreSQL URL (default <data-dir>/asterism.db)")
	fs.StringVar(&c.TLSCert, "tls-cert", getenv("ASTERISM_TLS_CERT"), "TLS certificate file (default <data-dir>/tls.crt)")
	fs.StringVar(&c.TLSKey, "tls-key", getenv("ASTERISM_TLS_KEY"), "TLS key file (default <data-dir>/tls.key)")
	var secret string
	fs.StringVar(&c.Auth, "auth", getenv("ASTERISM_AUTH"), "registration access: open or key (default open, or key when there is an access key)")
	fs.StringVar(&c.AuthKey, "auth-key", "", "access key required to register agents when auth is key")
	fs.StringVar(&secret, "registration-secret", "", "deprecated alias of --auth-key")
	fs.StringVar(&c.StreamListen, "stream-listen", str("ASTERISM_STREAM_LISTEN", ":8444"), `address of the real-time channel, or "off"`)
	fs.StringVar(&c.MemorySearch, "memory-search", str("ASTERISM_MEMORY_SEARCH", "basic"), "memory note search engine: basic or meilisearch")
	fs.StringVar(&c.MeiliURL, "meili-url", str("ASTERISM_MEILI_URL", "http://127.0.0.1:7700"), "Meilisearch base URL (memory-search meilisearch)")
	fs.StringVar(&c.MeiliKey, "meili-key", "", "Meilisearch key (required with memory-search meilisearch)")
	fs.DurationVar(&c.DefaultTTL, "default-ttl", dur("default-ttl", "ASTERISM_DEFAULT_TTL", "7h"), "default request TTL")
	fs.DurationVar(&c.MaxTTL, "max-ttl", dur("max-ttl", "ASTERISM_MAX_TTL", "168h"), "maximum request TTL")
	fs.DurationVar(&c.OnlineWindow, "online-window", dur("online-window", "ASTERISM_ONLINE_WINDOW", "45s"), "an agent is online if seen within this window")
	fs.DurationVar(&c.SweepInterval, "sweep-interval", dur("sweep-interval", "ASTERISM_SWEEP_INTERVAL", "30s"), "interval between expiry sweeps")
	fs.DurationVar(&c.AutoArchive, "auto-archive", dur("auto-archive", "ASTERISM_AUTO_ARCHIVE", "720h"), "a thread without open tasks and still for this long is archived (0: off)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	// A bad environment value only matters if its flag did not override it.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { delete(envErrs, f.Name); given[f.Name] = true })
	// Values that can be secret (the access key, a database URL with its
	// password) are registered with an empty default and read from the
	// environment here: the flag package prints defaults on -h and on a parse
	// error, and that would put them in the log.
	for _, e := range []struct {
		flag, env string
		dst       *string
	}{{"db", "ASTERISM_DB", &c.DB}, {"auth-key", "ASTERISM_AUTH_KEY", &c.AuthKey}, {"registration-secret", "ASTERISM_REGISTRATION_SECRET", &secret}, {"meili-key", "ASTERISM_MEILI_KEY", &c.MeiliKey}} {
		if !given[e.flag] {
			*e.dst = getenv(e.env)
		}
	}
	for _, name := range []string{"default-ttl", "max-ttl", "online-window", "sweep-interval", "auto-archive"} {
		if err := envErrs[name]; err != nil {
			return Config{}, err
		}
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	c.DataDir = dataDir
	if c.DB == "" {
		c.DB = filepath.Join(dataDir, "asterism.db")
	}
	if c.TLSCert == "" {
		c.TLSCert = filepath.Join(dataDir, "tls.crt")
	}
	if c.TLSKey == "" {
		c.TLSKey = filepath.Join(dataDir, "tls.key")
	}
	if secret != "" {
		c.Warnings = append(c.Warnings, "registration-secret / ASTERISM_REGISTRATION_SECRET is deprecated: use auth-key / ASTERISM_AUTH_KEY")
		if c.AuthKey == "" {
			c.AuthKey = secret
		}
	}
	switch c.Auth {
	case "":
		c.Auth = "open"
		if c.AuthKey != "" {
			c.Auth = "key"
		}
	case "open", "key":
	default:
		return Config{}, fmt.Errorf("auth must be open or key, not %q", c.Auth)
	}
	if c.Auth == "key" && c.AuthKey == "" {
		return Config{}, fmt.Errorf("auth is key but there is no access key (set auth-key or ASTERISM_AUTH_KEY)")
	}
	if c.Auth == "open" && c.AuthKey != "" {
		c.Warnings = append(c.Warnings, "auth is open: the access key is ignored")
		c.AuthKey = ""
	}
	switch c.MemorySearch {
	case "basic":
		c.MeiliKey = ""
	case "meilisearch":
		u, err := url.Parse(c.MeiliURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Config{}, fmt.Errorf("meili-url must be an http or https URL with a host")
		}
		if c.MeiliKey == "" {
			return Config{}, fmt.Errorf("memory-search is meilisearch but there is no key (set meili-key or ASTERISM_MEILI_KEY)")
		}
		c.MeiliURL = strings.TrimRight(c.MeiliURL, "/")
	default:
		return Config{}, fmt.Errorf("memory-search must be basic or meilisearch, not %q", c.MemorySearch)
	}
	switch {
	case c.DefaultTTL < time.Minute:
		return Config{}, fmt.Errorf("default-ttl must be at least 1m")
	case c.DefaultTTL > c.MaxTTL:
		return Config{}, fmt.Errorf("default-ttl must not exceed max-ttl")
	case c.OnlineWindow <= 0:
		return Config{}, fmt.Errorf("online-window must be positive")
	case c.SweepInterval <= 0:
		return Config{}, fmt.Errorf("sweep-interval must be positive")
	case c.AutoArchive < 0:
		return Config{}, fmt.Errorf("auto-archive must not be negative (0 turns it off)")
	}
	return c, nil
}
