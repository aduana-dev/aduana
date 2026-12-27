// Package advisory checks an app against practices that make it safer and easier to run,
// and says, for each one it doesn't follow, how much that matters and how to fix it.
// Every check is a pure function of facts the platform already holds: the image's SBOM
// and size, the app's workload security, and the shape of its recent logs.
package advisory

import (
	"fmt"
	"slices"
	"strings"

	"aduana/backend/internal/render"
)

// Status is whether an app follows a practice.
type Status string

const (
	Pass    Status = "pass"
	Fail    Status = "fail"
	Unknown Status = "unknown" // There isn't enough to tell yet; the summary says why
)

// Severities, most severe first, as the security scan names them.
const (
	Critical = "critical"
	High     = "high"
	Medium   = "medium"
	Low      = "low"
)

// Advice is one check's verdict on one app.
type Advice struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   Status `json:"status"`
	Severity string `json:"severity"` // Set when it fails
	Summary  string `json:"summary"`  // What was found, in one sentence
	Detail   string `json:"detail"`   // Why it matters and how to fix it
	// Snippets show the fix, such as a Dockerfile stage or a logger's setup.
	Snippets []Snippet      `json:"snippets,omitempty"`
	Evidence map[string]any `json:"evidence,omitempty"`
}

// Snippet is a short example of a fix.
type Snippet struct {
	Label    string `json:"label"`
	Language string `json:"language"` // dockerfile, go, javascript or python
	Code     string `json:"code"`
}

// Image is what the platform knows about the image an app runs.
type Image struct {
	// Scanned says whether the image's packages are known. When they aren't, NotScanned says why.
	Scanned    bool
	NotScanned string
	OS         string
	OSPackages []string

	// SizeBytes is the compressed size a node downloads, once measured. SizeFailed says the
	// last attempt to measure it failed; the caller logs why.
	SizeBytes  *int64
	SizeFailed bool
	Layers     int
	Platform   string

	// Buildpacks says aduana built the image without a Dockerfile, so advice about writing
	// one doesn't apply.
	Buildpacks bool
}

// LogStats is the shape of an app's recent log lines.
type LogStats struct {
	// Unavailable says why the lines couldn't be read. Empty means they were.
	Unavailable string
	Lines       uint64 // Lines looked at
	JSON        uint64 // Of which a JSON object
	JSONLevel   uint64 // Of which with a level the collector recognised
}

// Check runs every check on one app.
func Check(img Image, sec render.SecuritySpec, logs LogStats) []Advice {
	if img.Buildpacks {
		// Its base image brings a shell, and nobody deploying the app can take it out.
		return []Advice{Sudo(img, sec), Size(img), Logs(logs)}
	}
	return []Advice{Shell(img), Sudo(img, sec), Size(img), Logs(logs)}
}

func unknown(id, title, why string) Advice {
	return Advice{ID: id, Title: title, Status: Unknown, Summary: why}
}

// found is the packages in installed that are also in wanted, in installed's order.
func found(installed, wanted []string) []string {
	out := []string{}
	for _, p := range installed {
		if slices.Contains(wanted, p) {
			out = append(out, p)
		}
	}
	return out
}

// shellPackages are the OS packages that install a command shell.
var shellPackages = []string{
	"bash", "dash", "zsh", "ksh", "mksh", "loksh", "oksh", "tcsh", "csh", "fish", "yash", "posh",
	"busybox", "busybox-binsh", "busybox-static", "toybox",
}

const distrolessStage = `FROM golang:1.27 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /app ./cmd/server

# No shell, no package manager: only the binary
FROM gcr.io/distroless/static:nonroot
COPY --from=build /app /app
ENTRYPOINT ["/app"]`

// Shell checks that the image has no command shell.
func Shell(img Image) Advice {
	const id, title = "no-shell", "No shell in the image"
	if !img.Scanned {
		return unknown(id, title, img.NotScanned)
	}
	detail := "Someone who gets code running in the container, through a bug in the app or one of its libraries, can use a shell to look around, download tools and reach other services with ordinary commands. Without one they're limited to what the app's own binary can do. " +
		"Build the image in two stages, and base the one that ships on a distroless or scratch image that holds only the app and what it needs to run."
	shells := found(img.OSPackages, shellPackages)
	if len(shells) == 0 {
		return Advice{ID: id, Title: title, Status: Pass, Summary: "No package in the image installs a shell.",
			Detail: "This check reads the image's packages, so it can't see a shell binary copied in by hand, as distroless :debug images do."}
	}
	return Advice{
		ID: id, Title: title, Status: Fail, Severity: High,
		Summary:  fmt.Sprintf("The image has a shell: %s.", strings.Join(shells, ", ")),
		Detail:   detail,
		Snippets: []Snippet{{Label: "A Go app on distroless", Language: "dockerfile", Code: distrolessStage}},
		Evidence: map[string]any{"packages": shells, "os": img.OS},
	}
}

// sudoPackages are the OS packages that let a user run commands as another.
var sudoPackages = []string{"sudo", "sudo-ldap", "doas", "opendoas"}

// Sudo checks that the image has no sudo. Under aduana's defaults the container can't gain
// privileges, so sudo can't run, but the image may run elsewhere, and a setuid binary is
// one more thing to keep patched.
func Sudo(img Image, sec render.SecuritySpec) Advice {
	const id, title = "no-sudo", "No sudo for the app's user"
	if !img.Scanned {
		return unknown(id, title, img.NotScanned)
	}
	pkgs := found(img.OSPackages, sudoPackages)
	if len(pkgs) == 0 {
		return Advice{ID: id, Title: title, Status: Pass, Summary: "No package in the image installs sudo or doas."}
	}
	fix := " Remove it from the Dockerfile (for example, take sudo out of apt-get install), and do whatever needs root while building the image rather than when it runs."
	escalates := sec.AllowPrivilegeEscalation || sec.RunAsRoot || sec.Privileged
	if escalates {
		return Advice{
			ID: id, Title: title, Status: Fail, Severity: Critical,
			Summary:  fmt.Sprintf("The image has %s, and the app is allowed to gain privileges, so anyone running code in it may become root.", strings.Join(pkgs, ", ")),
			Detail:   "Running as a non-root user only protects the container if that user can't become root again. With sudo installed and privilege escalation allowed, a single command can undo it." + fix,
			Evidence: map[string]any{"packages": pkgs, "privilegeEscalation": true},
		}
	}
	return Advice{
		ID: id, Title: title, Status: Fail, Severity: Medium,
		Summary:  fmt.Sprintf("The image has %s. aduana blocks privilege escalation, so it can't be used here, but it doesn't belong in a runtime image.", strings.Join(pkgs, ", ")),
		Detail:   "sudo is a setuid program: it only works because the kernel lets it gain privileges. aduana runs the app as a non-root user with no_new_privs set, which stops that, but the same image run elsewhere, without those settings, gives whoever runs code in it a path to root." + fix,
		Evidence: map[string]any{"packages": pkgs, "privilegeEscalation": false},
	}
}

// Size thresholds, for the compressed size a node downloads.
const (
	mib        = 1 << 20
	sizeLow    = 100 * mib // Up to this is fine
	sizeMedium = 250 * mib
	sizeHigh   = 500 * mib
)

// fullDistros are OS names whose standard images carry far more than an app needs.
var fullDistros = []string{"debian", "ubuntu", "centos", "rocky", "almalinux", "redhat", "rhel", "fedora", "amazon", "oracle", "opensuse", "suse"}

// Size checks that the image is small enough to pull quickly.
func Size(img Image) Advice {
	const id, title = "image-size", "A small image"
	if img.SizeBytes == nil {
		if img.SizeFailed {
			return unknown(id, title, "The image's size can't be shown right now.")
		}
		return unknown(id, title, "The image's size hasn't been measured yet. It's checked every few minutes.")
	}
	size := *img.SizeBytes
	evidence := map[string]any{"bytes": size, "layers": img.Layers, "platform": img.Platform}
	if img.OS != "" {
		evidence["os"] = img.OS
	}
	summary := fmt.Sprintf("The image is %s to download", humanSize(size))
	if img.Layers > 0 {
		summary += fmt.Sprintf(", in %d layers", img.Layers)
	}
	if size <= sizeLow {
		return Advice{ID: id, Title: title, Status: Pass, Summary: summary + ".", Evidence: evidence}
	}
	severity := Low
	switch {
	case size > sizeHigh:
		severity = High
	case size > sizeMedium:
		severity = Medium
	}
	detail := "Every node that starts an instance has to download the image first, so a large one slows down deploys, scaling and recovery after a node fails, and it usually carries packages that only add vulnerabilities to patch. " +
		"Build in two stages and copy only what the app needs to run into the second, leave out compilers, caches and test files, and add a .dockerignore so the build context doesn't end up in the image."
	if os := strings.ToLower(img.OS); slices.ContainsFunc(fullDistros, func(d string) bool { return strings.HasPrefix(os, d) }) {
		detail += " The image is based on " + img.OS + ": a slim variant or a distroless image of the same family is usually a fraction of the size."
	}
	snippets := []Snippet{{Label: "A two-stage build", Language: "dockerfile", Code: distrolessStage}}
	if img.Buildpacks {
		snippets = nil
		detail = "Every node that starts an instance has to download the image first, so a large one slows down deploys, scaling and recovery after a node fails. " +
			"Check that development dependencies aren't installed for production, and keep large files the app doesn't need out of its source folder."
	}
	return Advice{
		ID: id, Title: title, Status: Fail, Severity: severity,
		Summary:  fmt.Sprintf("%s. Under %s is a good target.", summary, humanSize(sizeLow)),
		Detail:   detail,
		Snippets: snippets,
		Evidence: evidence,
	}
}

func humanSize(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= mib:
		return fmt.Sprintf("%d MiB", (b+mib/2)/mib)
	default:
		return fmt.Sprintf("%d KiB", (b+512)/1024)
	}
}

// The share of lines that must be JSON, and of those that must have a level, to pass.
const enough = 0.8

var logSnippets = []Snippet{
	{Label: "Go", Language: "go", Code: `logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
logger.Info("order placed", "order", id)
// {"time":"…","level":"INFO","msg":"order placed","order":42}`},
	{Label: "Node.js", Language: "javascript", Code: `import pino from "pino";
const logger = pino();
logger.info({ order: id }, "order placed");
// {"level":30,"time":…,"msg":"order placed","order":42}`},
	{Label: "Python", Language: "python", Code: `import structlog
structlog.configure(processors=[
    structlog.processors.add_log_level,
    structlog.processors.TimeStamper(fmt="iso"),
    structlog.processors.JSONRenderer(),
])
structlog.get_logger().info("order placed", order=order_id)
# {"order": 42, "event": "order placed", "level": "info", "timestamp": "…"}`},
}

// Logs checks that the app writes one JSON object per line, each with a level.
func Logs(l LogStats) Advice {
	const id, title = "json-logs", "Logs as JSON, with a level"
	if l.Unavailable != "" {
		return unknown(id, title, l.Unavailable)
	}
	if l.Lines == 0 {
		return unknown(id, title, "The app wrote no logs in the last 24 hours.")
	}
	evidence := map[string]any{"lines": l.Lines, "json": l.JSON, "withLevel": l.JSONLevel}
	jsonShare := float64(l.JSON) / float64(l.Lines)
	if jsonShare < enough {
		return Advice{
			ID: id, Title: title, Status: Fail, Severity: Medium,
			Summary:  fmt.Sprintf("%s of the app's recent log lines are JSON.", percent(jsonShare)),
			Detail:   "Plain text logs can only be searched for words. When each line is one JSON object, Observability can filter by any field (a user, an order, a status code), count errors by level, and link a line to its trace. Configure the app's logger to write JSON to standard output, one object per line, with the message, a level and any context as fields.",
			Snippets: logSnippets,
			Evidence: evidence,
		}
	}
	levelShare := float64(l.JSONLevel) / float64(l.JSON)
	if levelShare < enough {
		return Advice{
			ID: id, Title: title, Status: Fail, Severity: Low,
			Summary:  fmt.Sprintf("The app logs JSON, but only %s of those lines have a level.", percent(levelShare)),
			Detail:   "Without a level, errors can't be told apart from routine messages: they can't be filtered, counted or alerted on. Add a field named level, severity or lvl, set to debug, info, warn or error. Most loggers add it once it's turned on.",
			Snippets: logSnippets,
			Evidence: evidence,
		}
	}
	return Advice{ID: id, Title: title, Status: Pass,
		Summary:  fmt.Sprintf("%s of the app's recent log lines are JSON with a level.", percent(float64(l.JSONLevel)/float64(l.Lines))),
		Evidence: evidence}
}

func percent(f float64) string {
	p := int(f*100 + 0.5)
	if p == 100 && f < 1 {
		p = 99 // Don't round a shortfall away
	}
	return fmt.Sprintf("%d%%", p)
}
