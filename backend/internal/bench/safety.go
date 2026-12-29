package bench

import (
	"fmt"
	"net/url"
	"strings"
)

// The benchmark writes thousands of rows and signs in as people it invents, so it only
// ever runs against the stack deploy/bench/run.sh starts. These are that stack's
// addresses. There is deliberately no flag to point it anywhere else.
const (
	BenchDatabase     = "aduana_bench"
	BenchPostgresPort = "55432"
	BenchBackendPort  = "18080"
)

func loopback(host string) bool { return host == "127.0.0.1" || host == "localhost" || host == "::1" }

// CheckTarget refuses anything but the benchmark's own backend and database.
func CheckTarget(baseURL string, databaseURLs ...string) error {
	b, err := url.Parse(baseURL)
	if err != nil || b.Scheme != "http" || !loopback(b.Hostname()) || b.Port() != BenchBackendPort {
		return fmt.Errorf("refusing to run against %q: the benchmark only runs against its own backend on http://localhost:%s (start it with make bench)", baseURL, BenchBackendPort)
	}
	for _, raw := range databaseURLs {
		d, err := url.Parse(raw)
		if err != nil || !loopback(d.Hostname()) || d.Port() != BenchPostgresPort || strings.TrimPrefix(d.Path, "/") != BenchDatabase {
			// The URL holds a password, so it isn't echoed.
			return fmt.Errorf("refusing to use this database: the benchmark only uses the database %q on localhost:%s, which make bench creates and removes", BenchDatabase, BenchPostgresPort)
		}
	}
	return nil
}
