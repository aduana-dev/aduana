// Package config reads backend settings from the environment.
package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	GroupsClaim  string
	Label        string
	// RoleGroups maps a role's name to the IdP groups that grant it, from the
	// ADUANA_ROLE_<ROLE>_SG variables. Sign-in gives the most powerful role a user's
	// groups map to, and refuses anyone whose groups map to none.
	RoleGroups map[string][]string
}

// RolesFor is the roles that the groups map to, in name order.
func (o OIDC) RolesFor(groups []string) []string {
	out := []string{}
	for role, mapped := range o.RoleGroups {
		if slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(mapped, g) }) {
			out = append(out, role)
		}
	}
	slices.Sort(out)
	return out
}

// RoleEnv is the variable that names a role's groups: release-manager is
// ADUANA_ROLE_RELEASE_MANAGER_SG.
func RoleEnv(role string) string {
	return "ADUANA_ROLE_" + strings.ToUpper(strings.ReplaceAll(role, "-", "_")) + "_SG"
}

var roleName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// roleGroups reads every ADUANA_ROLE_<ROLE>_SG variable. Each holds one group, or several
// separated by commas.
func roleGroups(environ []string) (map[string][]string, []error) {
	out := map[string][]string{}
	var errs []error
	for _, kv := range environ {
		key, value, _ := strings.Cut(kv, "=")
		mid, ok := strings.CutPrefix(key, "ADUANA_ROLE_")
		if !ok {
			continue
		}
		if mid, ok = strings.CutSuffix(mid, "_SG"); !ok {
			continue
		}
		role := strings.ToLower(strings.ReplaceAll(mid, "_", "-"))
		if !roleName.MatchString(role) || len(role) > 40 {
			errs = append(errs, fmt.Errorf("%s doesn't name a role: use ADUANA_ROLE_<ROLE>_SG, such as ADUANA_ROLE_ADMIN_SG", key))
			continue
		}
		groups := []string{}
		for _, g := range strings.Split(value, ",") {
			if g = strings.TrimSpace(g); g != "" && !slices.Contains(groups, g) {
				groups = append(groups, g)
			}
		}
		if len(groups) == 0 {
			errs = append(errs, fmt.Errorf("%s must name at least one IdP group", key))
			continue
		}
		out[role] = groups
	}
	return out, errs
}

// Scan configures security scanning. Clusters run TrivyImage to list an image's packages;
// the backend runs TrivyPath as a client of a Trivy server (ServerURL) that keeps the
// vulnerability database and does the matching. The backend never keeps a database.
type Scan struct {
	Enabled     bool
	TrivyImage  string // Scanner image for scan steps in clusters
	TrivyPath   string // Trivy client binary the backend runs
	ServerURL   string // Trivy server that matches SBOMs; required while scanning is on
	ServerToken string // Token the Trivy server expects, if any
	// Ephemeral storage for scan steps, as Kubernetes quantities.
	StorageRequest, StorageLimit string
	// Concurrency is how many scans the platform has one cluster run at once. More wait
	// their turn: each scan pulls a whole image, and a cluster asked to pull dozens at
	// once has little left for the apps it runs.
	Concurrency int
}

// Buildpacks names what builds without a Dockerfile use, for the whole installation. The
// images are public, and aduana maintains none of them.
type Buildpacks struct {
	Builder   string   // Holds the language toolchains
	BaseImage string   // What built apps sit on; empty uses the one the builder names
	Addons    []string // Images with more buildpacks, tried before the builder's own
	Rebaser   string   // The tool that puts a newer base image under a built app
}

// Telemetry names what observed clusters run on every node: OBIImage is the eBPF engine and
// CollectorImage the collector beside it. Where a cluster stores what they gather is set
// per cluster, not here.
type Telemetry struct {
	OBIImage       string
	CollectorImage string
}

type Config struct {
	HTTPAddr           string
	DatabaseURL        string // aduana_app: serves requests
	MigrateDatabaseURL string // aduana_owner: migrations and partition upkeep
	MasterKey          []byte
	PublicURL          string
	// AlternateURLs are other addresses the UI is opened at, such as http://localhost:5173
	// next to a tunnel's public address. Sign-in returns to the one in use. Everything
	// sent outside aduana, such as webhook URLs and MCP, uses PublicURL.
	AlternateURLs     []string
	AgentURL          string // Where agents dial; defaults to PublicURL
	AgentImage        string
	AgentPullSecret   string // A .dockerconfigjson for pulling AgentImage, or empty
	AgentVersion      string // What agents should be running
	OIDC              OIDC
	TrustProxyHeaders bool
	// TrustedProxyCount is how many proxies in a row each add the address of whoever
	// connected to them to X-Forwarded-For, before a request gets here.
	TrustedProxyCount int
	// AllowInternalWebhooks lets deploy webhooks call loopback and private addresses, for
	// a self-hosted install whose notification targets sit on the same network. Off by
	// default: webhooks can't reach the backend's own host or the cluster's services.
	// Link-local addresses, where clouds serve instance credentials, stay blocked either way.
	AllowInternalWebhooks bool
	AuditRetentionMonths  int
	Scan                  Scan
	Buildpacks            Buildpacks
	Telemetry             Telemetry
	AgentOTLP             AgentOTLP
	PeerAddr              string // Where other replicas reach this one, for forwarded logs; empty listens nowhere
	PeerURL               string // How other replicas address this one; empty turns forwarding off
	MCP                   MCP
}

// AgentOTLP says where every cluster's agent pushes its own traces, metrics and logs. It
// is one setting for all clusters, written into each install manifest, so a cluster picks
// up a change the next time its manifest is applied. Empty, agents push nothing.
type AgentOTLP struct {
	Endpoint string // An OTLP endpoint the clusters can reach, such as https://otel.example.com:4318
	Protocol string // http/protobuf or grpc
	Headers  string // name=value pairs separated by commas, such as a token the collector asks for
}

// MCP is the endpoint that MCP clients such as Claude Code use, and aduana's OAuth
// authorization server for them.
type MCP struct {
	Enabled        bool
	ConnectionDays int // How long a connection lasts before the person allows the client again
}

// MCPUnavailable says why the MCP endpoint can't run with this public URL, or "" when it
// can. OAuth issuers and resource URLs need HTTPS, except on the local machine, and the
// well-known documents live at the host's root, so the URL can't have a path.
func (c Config) MCPUnavailable() string {
	u, err := url.Parse(c.PublicURL)
	if err != nil {
		return "ADUANA_PUBLIC_URL is not a valid URL"
	}
	if u.Path != "" && u.Path != "/" {
		return "ADUANA_PUBLIC_URL has a path; MCP needs aduana at the root of its host"
	}
	host := u.Hostname()
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !local {
		return "ADUANA_PUBLIC_URL is not HTTPS; MCP needs HTTPS outside the local machine"
	}
	return ""
}

// URLFor is the address a request for host came in on: the public URL, or the alternate
// URL with that host. Any other host gets the public URL, so a forged Host header can
// only send people to addresses that were configured.
func (c Config) URLFor(host string) string {
	for _, a := range c.AlternateURLs {
		if u, err := url.Parse(a); err == nil && strings.EqualFold(u.Host, host) {
			return a
		}
	}
	return c.PublicURL
}

func Load() (Config, error) {
	c := Config{
		HTTPAddr:           env("ADUANA_HTTP_ADDR", ":8080"),
		DatabaseURL:        os.Getenv("ADUANA_DATABASE_URL"),
		MigrateDatabaseURL: os.Getenv("ADUANA_MIGRATE_DATABASE_URL"),
		PublicURL:          strings.TrimRight(os.Getenv("ADUANA_PUBLIC_URL"), "/"),
		AgentURL:           strings.TrimRight(os.Getenv("ADUANA_AGENT_URL"), "/"),
		AgentImage:         env("ADUANA_AGENT_IMAGE", "aduana-agent:dev"),
		AgentPullSecret:    os.Getenv("ADUANA_AGENT_PULL_SECRET"),
		AgentVersion:       env("ADUANA_AGENT_VERSION", "0.24.0"),
		OIDC: OIDC{
			Issuer:       os.Getenv("ADUANA_OIDC_ISSUER"),
			ClientID:     os.Getenv("ADUANA_OIDC_CLIENT_ID"),
			ClientSecret: os.Getenv("ADUANA_OIDC_CLIENT_SECRET"),
			GroupsClaim:  env("ADUANA_OIDC_GROUPS_CLAIM", "groups"),
			Label:        env("ADUANA_OIDC_LABEL", "Single sign-on"),
		},
		Scan: Scan{
			Enabled:        os.Getenv("ADUANA_SCANNING") != "off",
			TrivyImage:     env("ADUANA_TRIVY_IMAGE", "aquasec/trivy:0.77.0"),
			TrivyPath:      env("ADUANA_TRIVY_PATH", "trivy"),
			ServerURL:      strings.TrimSuffix(os.Getenv("ADUANA_TRIVY_SERVER"), "/"),
			ServerToken:    os.Getenv("ADUANA_TRIVY_SERVER_TOKEN"),
			StorageRequest: env("ADUANA_SCAN_STORAGE_REQUEST", "2Gi"),
			StorageLimit:   env("ADUANA_SCAN_STORAGE_LIMIT", "10Gi"),
		},
		Buildpacks: Buildpacks{
			Builder:   env("ADUANA_BUILDPACK_BUILDER", "paketobuildpacks/ubuntu-noble-builder:0.0.257@sha256:231ba61544a70cdd3d3a6fcc75cc0f857f7a97e625effbe0f2f2bccc2d200730"),
			BaseImage: strings.TrimSpace(os.Getenv("ADUANA_BUILDPACK_BASE_IMAGE")),
			Addons:    addons(),
			Rebaser:   env("ADUANA_BUILDPACK_LIFECYCLE", "buildpacksio/lifecycle:0.21.32"),
		},
		Telemetry: Telemetry{
			OBIImage:       env("ADUANA_OBI_IMAGE", "otel/ebpf-instrument:v1.0.0"),
			CollectorImage: env("ADUANA_OTELCOL_IMAGE", "otel/opentelemetry-collector-contrib:0.166.0"),
		},
		AgentOTLP: AgentOTLP{
			Endpoint: strings.TrimSpace(os.Getenv("ADUANA_AGENT_OTLP_ENDPOINT")),
			Protocol: env("ADUANA_AGENT_OTLP_PROTOCOL", "http/protobuf"),
			Headers:  strings.TrimSpace(os.Getenv("ADUANA_AGENT_OTLP_HEADERS")),
		},
		TrustProxyHeaders:     os.Getenv("ADUANA_TRUST_PROXY_HEADERS") == "true",
		AllowInternalWebhooks: os.Getenv("ADUANA_ALLOW_INTERNAL_WEBHOOKS") == "true",
	}
	if c.AgentURL == "" {
		c.AgentURL = c.PublicURL
	}
	var errs []error
	for _, a := range strings.Split(os.Getenv("ADUANA_ALTERNATE_URLS"), ",") {
		a = strings.TrimRight(strings.TrimSpace(a), "/")
		if a == "" {
			continue
		}
		if u, err := url.Parse(a); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
			errs = append(errs, fmt.Errorf("ADUANA_ALTERNATE_URLS: %q must be an absolute http or https URL without a path", a))
			continue
		}
		c.AlternateURLs = append(c.AlternateURLs, a)
	}
	c.PeerAddr, c.PeerURL = peer(os.Getenv("ADUANA_PEER_ADDR"), os.Getenv("ADUANA_PEER_URL"), os.Getenv("POD_IP"))
	if c.AgentPullSecret != "" && !json.Valid([]byte(c.AgentPullSecret)) {
		errs = append(errs, errors.New("ADUANA_AGENT_PULL_SECRET must be a .dockerconfigjson document"))
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("ADUANA_DATABASE_URL is required"))
	}
	if c.MigrateDatabaseURL == "" {
		errs = append(errs, errors.New("ADUANA_MIGRATE_DATABASE_URL is required"))
	}
	if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, errors.New("ADUANA_PUBLIC_URL must be an absolute URL"))
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("ADUANA_MASTER_KEY"))
	if err != nil || len(key) != 32 {
		errs = append(errs, errors.New("ADUANA_MASTER_KEY must be 32 bytes, base64-encoded"))
	}
	c.MasterKey = key
	// Sign-in is OIDC only, so the backend can't run without an IdP and a way to be Admin.
	if c.OIDC.Issuer == "" {
		errs = append(errs, errors.New("ADUANA_OIDC_ISSUER is required: people sign in through your IdP"))
	}
	if c.OIDC.ClientID == "" {
		errs = append(errs, errors.New("ADUANA_OIDC_CLIENT_ID is required"))
	}
	groups, roleErrs := roleGroups(os.Environ())
	errs = append(errs, roleErrs...)
	c.OIDC.RoleGroups = groups
	if _, ok := groups["admin"]; !ok && len(roleErrs) == 0 {
		errs = append(errs, errors.New("ADUANA_ROLE_ADMIN_SG is required: name the IdP group whose members are Admins"))
	}
	if c.Scan.Enabled && c.Scan.ServerURL == "" {
		errs = append(errs, errors.New("ADUANA_TRIVY_SERVER is required while scanning is on: the backend matches scans on a Trivy server. Set ADUANA_SCANNING=off to disable scanning"))
	}
	scans, err := strconv.Atoi(env("ADUANA_SCAN_CONCURRENCY", "3"))
	if err != nil || scans < 1 {
		errs = append(errs, errors.New("ADUANA_SCAN_CONCURRENCY must be a positive number"))
	}
	c.Scan.Concurrency = scans
	months, err := strconv.Atoi(env("ADUANA_AUDIT_RETENTION_MONTHS", "12"))
	if err != nil || months < 1 {
		errs = append(errs, fmt.Errorf("ADUANA_AUDIT_RETENTION_MONTHS must be a positive number"))
	}
	c.AuditRetentionMonths = months
	proxies, err := strconv.Atoi(env("ADUANA_TRUSTED_PROXY_COUNT", "1"))
	if err != nil || proxies < 1 {
		errs = append(errs, errors.New("ADUANA_TRUSTED_PROXY_COUNT must be a positive number"))
	}
	c.TrustedProxyCount = proxies
	errs = append(errs, c.AgentOTLP.check()...)
	c.MCP.Enabled = os.Getenv("ADUANA_MCP") != "off"
	days, err := strconv.Atoi(env("ADUANA_MCP_CONNECTION_DAYS", "7"))
	if err != nil || days < 1 || days > 90 {
		errs = append(errs, fmt.Errorf("ADUANA_MCP_CONNECTION_DAYS must be a number of days from 1 to 90"))
	}
	c.MCP.ConnectionDays = days
	return c, errors.Join(errs...)
}

func (a AgentOTLP) check() []error {
	var errs []error
	if a.Endpoint == "" {
		if a.Headers != "" {
			errs = append(errs, errors.New("ADUANA_AGENT_OTLP_HEADERS is set without ADUANA_AGENT_OTLP_ENDPOINT"))
		}
		return errs
	}
	if u, err := url.Parse(a.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("ADUANA_AGENT_OTLP_ENDPOINT must be an absolute http or https URL, such as https://otel.example.com:4318"))
	}
	if a.Protocol != "http/protobuf" && a.Protocol != "grpc" {
		errs = append(errs, fmt.Errorf("ADUANA_AGENT_OTLP_PROTOCOL must be http/protobuf or grpc, not %q", a.Protocol))
	}
	for _, pair := range strings.Split(a.Headers, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		name, _, ok := strings.Cut(pair, "=")
		// The value isn't quoted in the message: it is usually a token.
		if !ok || strings.TrimSpace(name) == "" || strings.ContainsFunc(pair, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			errs = append(errs, errors.New("ADUANA_AGENT_OTLP_HEADERS must be name=value pairs separated by commas"))
			break
		}
	}
	return errs
}

// addons are the images with more buildpacks. Rust is one because no public builder holds
// it. An empty variable, unlike an unset one, means none.
func addons() []string {
	v, set := os.LookupEnv("ADUANA_BUILDPACK_ADDONS")
	if !set {
		v = "paketocommunity/rust:0.92.10@sha256:b36984d6fe82b544e0124152f146262c9a404349ba3cc3f80c19975c33f0e42e"
	}
	out := []string{}
	for _, a := range strings.Split(v, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// peer works out the replica-to-replica listener. In Kubernetes, POD_IP is enough: the
// listener defaults to :8091 and is addressed by the pod's IP.
func peer(addr, advertised, podIP string) (string, string) {
	if addr == "" && (advertised != "" || podIP != "") {
		addr = ":8091"
	}
	if advertised == "" && podIP != "" && addr != "" {
		_, port, err := net.SplitHostPort(addr)
		if err == nil {
			advertised = "http://" + net.JoinHostPort(podIP, port)
		}
	}
	return addr, strings.TrimRight(advertised, "/")
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
