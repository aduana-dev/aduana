package gitprovider

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrNotInstalled means the GitHub App isn't installed on a repo's owner, or its
// installation there doesn't include the repo.
var ErrNotInstalled = errors.New("the GitHub App isn't installed")

// ErrAppRejected means GitHub didn't accept the JWT: the App ID is wrong, or the private
// key isn't the App's, or was revoked.
var ErrAppRejected = errors.New("GitHub rejected the App's ID or private key")

// githubApp signs in as a GitHub App. It proves it is the App with a short JWT signed by
// the App's private key, and calls the API about a repo with an installation token, which
// GitHub issues for an hour.
type githubApp struct {
	id  int64
	key *rsa.PrivateKey
	// keyID tells keys apart in the cache, so a new key never reuses an old key's tokens.
	keyID string
}

// ParseAppKey reads a GitHub App's private key, as the .pem file GitHub hands out
// (PKCS#1), or converted to PKCS#8.
func ParseAppKey(raw []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(bytes.TrimSpace(raw))
	if block == nil {
		return nil, errors.New("the private key isn't in PEM format. Paste the whole .pem file GitHub gave you, with its BEGIN and END lines")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the private key couldn't be read. Paste the .pem file GitHub gave you")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private key isn't an RSA key, which GitHub Apps use")
	}
	return rk, nil
}

func newGitHubApp(id int64, rawKey []byte) (*githubApp, error) {
	if id <= 0 {
		return nil, errors.New("enter the GitHub App's ID")
	}
	key, err := ParseAppKey(rawKey)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(rawKey)
	return &githubApp{id: id, key: key, keyID: hex.EncodeToString(sum[:8])}, nil
}

// now is the clock, which tests move.
var now = time.Now

// jwt is the App's own credential, for the /app endpoints. GitHub accepts at most ten
// minutes, and iat is set a minute back for clock drift, as GitHub recommends.
func (a *githubApp) jwt() (string, error) {
	t := now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": t.Add(-time.Minute).Unix(), "exp": t.Add(9 * time.Minute).Unix(), "iss": fmt.Sprint(a.id),
	})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// asApp is a client that calls the API as the App itself.
func (g *github) asApp() (client, error) {
	token, err := g.app.jwt()
	if err != nil {
		return client{}, err
	}
	return client{token: token, http: g.http}, nil
}

// appErr names the App's credentials, rather than a token, when GitHub refuses the JWT.
func appErr(err error) error {
	if errors.Is(err, ErrUnauthorized) {
		return fmt.Errorf("%w (%w)", ErrAppRejected, err)
	}
	return err
}

// appCache keeps installation IDs and tokens between calls, so a poll every few seconds
// doesn't ask GitHub for a new token each time. Providers are made per call, so it is
// shared by all of them, keyed by server, App and key.
var appCache = struct {
	sync.Mutex
	installs map[string]cachedInstall
	tokens   map[string]cachedToken
}{installs: map[string]cachedInstall{}, tokens: map[string]cachedToken{}}

type cachedInstall struct {
	id      int64
	expires time.Time
}

type cachedToken struct {
	token   string
	expires time.Time
}

// installTTL is how long an owner's installation is remembered. An App installed again
// gets a new ID, which is then picked up within this time.
const installTTL = 10 * time.Minute

// tokenMargin is how long before it expires a cached token is replaced.
const tokenMargin = 5 * time.Minute

func (g *github) cacheKey(parts ...string) string {
	return strings.Join(append([]string{g.api, fmt.Sprint(g.app.id), g.app.keyID}, parts...), "|")
}

// installation finds the App's installation on a repo's owner. An installation belongs to
// one user or organization, so it is remembered per owner. Asking by repo works for both.
func (g *github) installation(ctx context.Context, owner, name string) (int64, error) {
	key := g.cacheKey("owner", strings.ToLower(owner))
	appCache.Lock()
	c, ok := appCache.installs[key]
	appCache.Unlock()
	if ok && now().Before(c.expires) {
		return c.id, nil
	}
	app, err := g.asApp()
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	err = app.get(ctx, fmt.Sprintf("%s/repos/%s/%s/installation", g.api, owner, name), &out)
	if errors.Is(err, ErrNotFound) {
		o, _ := url.PathUnescape(owner)
		r, _ := url.PathUnescape(name)
		return 0, fmt.Errorf("%w on %s, or its installation there doesn't include %s", ErrNotInstalled, o, r)
	}
	if err != nil {
		return 0, appErr(err)
	}
	appCache.Lock()
	appCache.installs[key] = cachedInstall{id: out.ID, expires: now().Add(installTTL)}
	appCache.Unlock()
	return out.ID, nil
}

// installationToken is a token with everything the App was granted on the installation,
// reused until shortly before it expires.
func (g *github) installationToken(ctx context.Context, id int64) (string, error) {
	key := g.cacheKey("token", fmt.Sprint(id))
	appCache.Lock()
	c, ok := appCache.tokens[key]
	appCache.Unlock()
	if ok && now().Add(tokenMargin).Before(c.expires) {
		return c.token, nil
	}
	tok, err := g.mintToken(ctx, id, nil)
	if err != nil {
		return "", err
	}
	appCache.Lock()
	appCache.tokens[key] = tok
	appCache.Unlock()
	return tok.token, nil
}

// mintToken asks GitHub for an installation token. body narrows it to some repos and
// permissions; nil grants everything the installation has.
func (g *github) mintToken(ctx context.Context, id int64, body any) (cachedToken, error) {
	app, err := g.asApp()
	if err != nil {
		return cachedToken{}, err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := app.send(ctx, "POST", fmt.Sprintf("%s/app/installations/%d/access_tokens", g.api, id), body, &out); err != nil {
		return cachedToken{}, appErr(err)
	}
	if out.Token == "" {
		return cachedToken{}, errors.New("GitHub returned no installation token")
	}
	return cachedToken{token: out.Token, expires: out.ExpiresAt}, nil
}

// appCloneToken is a fresh token that can only read one repo's contents, for a build pod.
// It isn't cached: each build gets the full hour, well past the build timeout.
func (g *github) appCloneToken(ctx context.Context, repo string) (string, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	id, err := g.installation(ctx, o, r)
	if err != nil {
		return "", err
	}
	_, name, _ := strings.Cut(repo, "/")
	tok, err := g.mintToken(ctx, id, map[string]any{
		"repositories": []string{name},
		"permissions":  map[string]string{"contents": "read"},
	})
	return tok.token, err
}

// checkApp proves the App ID and key: GET /app answers only to a JWT the App signed.
func (g *github) checkApp(ctx context.Context) (ServerInfo, error) {
	app, err := g.asApp()
	if err != nil {
		return ServerInfo{}, err
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := app.get(ctx, g.api+"/app", &out); err != nil {
		return ServerInfo{}, appErr(err)
	}
	return ServerInfo{Product: "GitHub App " + out.Name}, nil
}

// appOwners lists the users and organizations the App is installed on. Suspended
// installations can't be used, so they're left out.
func (g *github) appOwners(ctx context.Context) ([]Owner, error) {
	installs, err := g.appInstallations(ctx)
	if err != nil {
		return nil, err
	}
	owners := make([]Owner, len(installs))
	for i, in := range installs {
		owners[i] = in.owner
	}
	return owners, nil
}

type appInstallation struct {
	id    int64
	owner Owner
	// all is true when the installation can read every repo of its owner, rather than
	// the ones picked for it.
	all bool
}

// appInstallations lists where the App is installed, leaving out suspended installations.
func (g *github) appInstallations(ctx context.Context) ([]appInstallation, error) {
	app, err := g.asApp()
	if err != nil {
		return nil, err
	}
	out := []appInstallation{}
	for page := 1; len(out) < maxOwners; page++ {
		var installs []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"account"`
			SuspendedAt         *time.Time `json:"suspended_at"`
			RepositorySelection string     `json:"repository_selection"`
		}
		if err := app.get(ctx, fmt.Sprintf("%s/app/installations?per_page=100&page=%d", g.api, page), &installs); err != nil {
			return nil, appErr(err)
		}
		for _, in := range installs {
			if in.SuspendedAt != nil || in.Account.Login == "" {
				continue
			}
			kind := "organization"
			if in.Account.Type == "User" {
				kind = "user"
			}
			out = append(out, appInstallation{id: in.ID, owner: Owner{Key: in.Account.Login, Name: in.Account.Login, Kind: kind}, all: in.RepositorySelection == "all"})
		}
		if len(installs) < 100 {
			break
		}
	}
	return out, nil
}

// appRepos lists the repos each installation was given, or only owner's.
func (g *github) appRepos(ctx context.Context, owner string) ([]RepoRef, error) {
	installs, err := g.appInstallations(ctx)
	if err != nil {
		return nil, err
	}
	repos := []RepoRef{}
	for _, in := range installs {
		if owner != "" && !strings.EqualFold(owner, in.owner.Key) {
			continue
		}
		token, err := g.installationToken(ctx, in.id)
		if err != nil {
			return nil, err
		}
		c := client{token: token, http: g.http}
		for page := 1; len(repos) < maxRepos; page++ {
			var out struct {
				Repositories []githubRepo `json:"repositories"`
			}
			if err := c.get(ctx, fmt.Sprintf("%s/installation/repositories?per_page=100&page=%d", g.api, page), &out); err != nil {
				return nil, err
			}
			for _, r := range out.Repositories {
				repos = append(repos, r.ref())
			}
			if len(out.Repositories) < 100 {
				break
			}
		}
	}
	return repos, nil
}
