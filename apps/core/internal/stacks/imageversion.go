package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// A container's version is read from its image, never guessed. The image
// a stack pins by digest is looked up in its registry (anonymously, the
// way a pull is), and its config's labels say the version:
//
//  1. org.opencontainers.image.version, when it is a version (1.7.0,
//     v1.10.12-amd64; not main or a base image's e8a527a2-ls87);
//  2. else linuxserver.io's build_version ("Version:- v4.0.8 ...");
//  3. else the reference's tag, when it is a version (app:1.2.3@sha256:...).
//
// Anything else has no version: Homarr labels its images "main", and
// Frigate's carry no labels.

// versionRE is what a version looks like: digits and dots, optionally
// after a v and before a suffix.
var versionRE = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)+([-+][0-9A-Za-z.]+)?$`)

// archSuffixRE is a build's architecture at the end of a version.
var archSuffixRE = regexp.MustCompile(`-(amd64|arm64|x86_64|aarch64)$`)

// lsioVersionRE is linuxserver.io's build_version label.
var lsioVersionRE = regexp.MustCompile(`^Version:-\s*(\S+)`)

func cleanVersion(v string) string {
	v = strings.TrimSpace(v)
	if !versionRE.MatchString(v) {
		return ""
	}
	return archSuffixRE.ReplaceAllString(v, "")
}

// imageRef is a parsed image reference.
type imageRef struct {
	registry, repo, tag, digest string
}

// parseImageRef reads [registry/]repo[:tag][@sha256:...], with Docker
// Hub's defaults.
func parseImageRef(ref string) (imageRef, error) {
	var r imageRef
	rest := ref
	if i := strings.Index(rest, "@"); i >= 0 {
		rest, r.digest = rest[:i], rest[i+1:]
		if !strings.HasPrefix(r.digest, "sha256:") {
			return r, fmt.Errorf("%q: not a sha256 digest", ref)
		}
	}
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		rest, r.tag = rest[:i], rest[i+1:]
	}
	first, after, ok := strings.Cut(rest, "/")
	if ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r.registry, r.repo = first, after
	} else {
		r.registry, r.repo = "docker.io", rest
	}
	if r.registry == "docker.io" && !strings.Contains(r.repo, "/") {
		r.repo = "library/" + r.repo
	}
	if r.repo == "" {
		return r, fmt.Errorf("%q: no repository", ref)
	}
	return r, nil
}

// imageLabels are the labels in an image config.
type imageLabels map[string]string

// versionOf is what ref's labels say of its version, else its tag's.
func versionOf(ref imageRef, labels imageLabels) string {
	if v := cleanVersion(labels["org.opencontainers.image.version"]); v != "" {
		return v
	}
	if m := lsioVersionRE.FindStringSubmatch(labels["build_version"]); m != nil {
		if v := cleanVersion(m[1]); v != "" {
			return v
		}
	}
	return cleanVersion(ref.tag)
}

// imageVersionTimeout bounds asking a registry about one image.
const imageVersionTimeout = 30 * time.Second

// registryImageVersion reads the version of the image ref. A reference
// with no digest is not looked up: what its tag names can change, so only
// a tag that is itself a version is taken.
func registryImageVersion(ctx context.Context, client *http.Client, ref string) (string, error) {
	r, err := parseImageRef(ref)
	if err != nil {
		return "", err
	}
	if r.digest == "" {
		return cleanVersion(r.tag), nil
	}
	ctx, cancel := context.WithTimeout(ctx, imageVersionTimeout)
	defer cancel()
	reg := &registry{client: client, host: r.registry, repo: r.repo}
	if reg.host == "docker.io" {
		reg.host = "registry-1.docker.io"
	}
	labels, err := reg.labels(ctx, r.digest)
	if err != nil {
		return "", fmt.Errorf("%s: %w", ref, err)
	}
	return versionOf(r, labels), nil
}

// registry is one repository of an OCI registry, asked anonymously.
type registry struct {
	client     *http.Client
	host, repo string
	token      string
}

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// maxRegistryBody bounds what is read of one answer.
const maxRegistryBody = 4 << 20

// get fetches path under the repository, taking an anonymous token when
// the registry asks for one.
func (g *registry) get(ctx context.Context, path, accept string, out any) error {
	for try := 0; try < 2; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+g.host+"/v2/"+g.repo+"/"+path, nil)
		if err != nil {
			return err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if g.token != "" {
			req.Header.Set("Authorization", "Bearer "+g.token)
		}
		res, err := g.client.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxRegistryBody))
		res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode == http.StatusUnauthorized && g.token == "" && try == 0 {
			if err := g.login(ctx, res.Header.Get("WWW-Authenticate")); err != nil {
				return err
			}
			continue
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", path, res.Status)
		}
		return json.Unmarshal(body, out)
	}
	return errors.New("not authorized")
}

var challengeRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

// login takes an anonymous pull token from the realm a Bearer challenge
// names.
func (g *registry) login(ctx context.Context, challenge string) error {
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		return fmt.Errorf("unsupported challenge %q", challenge)
	}
	p := map[string]string{}
	for _, m := range challengeRE.FindAllStringSubmatch(challenge, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" {
		return fmt.Errorf("bad token realm %q", p["realm"])
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+g.repo+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	res, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("token: %s", res.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxRegistryBody)).Decode(&t); err != nil {
		return err
	}
	g.token = t.Token
	if g.token == "" {
		g.token = t.AccessToken
	}
	if g.token == "" {
		return errors.New("token: empty")
	}
	return nil
}

// labels reads the labels of the image at digest: through an index to its
// linux/amd64 manifest, then its config.
func (g *registry) labels(ctx context.Context, digest string) (imageLabels, error) {
	var m struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := g.get(ctx, "manifests/"+digest, manifestTypes, &m); err != nil {
		return nil, err
	}
	if len(m.Manifests) > 0 {
		next := ""
		for _, e := range m.Manifests {
			if e.Platform.OS == "linux" && e.Platform.Architecture == "amd64" {
				next = e.Digest
				break
			}
		}
		if next == "" {
			return nil, errors.New("no linux/amd64 image")
		}
		m.Manifests = nil
		if err := g.get(ctx, "manifests/"+next, manifestTypes, &m); err != nil {
			return nil, err
		}
	}
	if m.Config.Digest == "" {
		return nil, errors.New("no image config")
	}
	var c struct {
		Config struct {
			Labels imageLabels `json:"Labels"`
		} `json:"config"`
	}
	if err := g.get(ctx, "blobs/"+m.Config.Digest, "", &c); err != nil {
		return nil, err
	}
	return c.Config.Labels, nil
}

// resolveImages asks for the version of each of a's images not asked yet,
// or whose last ask failed; it reports whether a changed.
func (s *Service) resolveImages(ctx context.Context, a *appVersions) bool {
	changed := false
	for name, iv := range a.Images {
		if iv.Read && iv.Error == "" {
			continue
		}
		v, err := s.imageVersion(ctx, iv.Image)
		iv.Read, iv.Version, iv.Error = true, v, ""
		if err != nil {
			iv.Error = err.Error()
			s.log.Warn("stack image version not read", "image", iv.Image, "error", err)
		}
		a.Images[name] = iv
		changed = true
	}
	return changed
}
