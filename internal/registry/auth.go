package registry

import (
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

// Environment variables that supply registry credentials without a docker
// config. They apply only to the one registry named by BACKROOM_REGISTRY_HOST,
// so a backroom.yaml naming another host never receives them; the docker
// config and its credential helpers are the per-registry way.
const (
	// EnvHost names the single registry host the variables below apply to.
	EnvHost     = "BACKROOM_REGISTRY_HOST"
	EnvUsername = "BACKROOM_REGISTRY_USERNAME"
	EnvPassword = "BACKROOM_REGISTRY_PASSWORD"
	// EnvToken is a bearer token sent as is, for registries behind a token
	// service you already authenticated with.
	EnvToken = "BACKROOM_REGISTRY_TOKEN"
	// EnvGitHubToken is used for ghcr.io only, as the password of a
	// personal access token or GITHUB_TOKEN.
	EnvGitHubToken = "GITHUB_TOKEN" //nolint:gosec // an environment variable name, not a credential
	envGitHubActor = "GITHUB_ACTOR"
)

// Keychain resolves registry credentials in this order: BACKROOM_REGISTRY_*
// variables when the registry is the BACKROOM_REGISTRY_HOST, GITHUB_TOKEN for ghcr.io, then the docker config (DOCKER_CONFIG
// or ~/.docker/config.json) including its credential helpers, then anonymous.
type Keychain struct {
	// Getenv reads the environment; nil means os.Getenv.
	Getenv func(string) string
	// Fallback is the keychain used when no variable applies; nil means the
	// docker config keychain.
	Fallback authn.Keychain
}

// Resolve implements authn.Keychain.
func (k Keychain) Resolve(res authn.Resource) (authn.Authenticator, error) {
	get := k.Getenv
	if get == nil {
		get = os.Getenv
	}
	scoped := hostMatches(get(EnvHost), res.RegistryStr())
	if tok := get(EnvToken); tok != "" && scoped {
		return authn.FromConfig(authn.AuthConfig{RegistryToken: tok}), nil
	}
	if pw := get(EnvPassword); pw != "" && scoped {
		user := get(EnvUsername)
		if user == "" {
			user = "backroom"
		}
		return authn.FromConfig(authn.AuthConfig{Username: user, Password: pw}), nil
	}
	if tok := get(EnvGitHubToken); tok != "" && res.RegistryStr() == "ghcr.io" {
		user := get(envGitHubActor)
		if user == "" {
			user = "backroom"
		}
		return authn.FromConfig(authn.AuthConfig{Username: user, Password: tok}), nil
	}
	fb := k.Fallback
	if fb == nil {
		fb = authn.DefaultKeychain
	}
	return fb.Resolve(res)
}

func hostMatches(configured, registry string) bool {
	if configured == "" {
		return false
	}
	reg, err := name.NewRegistry(configured)
	if err != nil {
		return false
	}
	return strings.EqualFold(reg.RegistryStr(), registry)
}

// RepoName returns the store name Pull files an image under: the lowercase
// registry host (docker's default is index.docker.io) and normalized repository.
func RepoName(ref string) (string, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return "", err
	}
	return strings.ToLower(r.Context().RegistryStr()) + "/" + r.Context().RepositoryStr(), nil
}

// Host returns the registry host of an image reference such as
// ghcr.io/org/name:tag, applying docker's default (index.docker.io).
func Host(ref string) (string, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return "", err
	}
	return strings.ToLower(r.Context().RegistryStr()), nil
}

// LooksLikeRegistryRef reports whether an image name starts with a registry
// host (a dot or a port in the first path element, or localhost), which is
// what separates "ghcr.io/org/img" from a local store name "org/img".
func LooksLikeRegistryRef(imageName string) bool {
	first, _, found := strings.Cut(imageName, "/")
	if !found {
		return false
	}
	return strings.ContainsAny(first, ".:") || first == "localhost"
}
