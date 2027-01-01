package builder

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/docker/cli/cli/config"
	bkclient "github.com/moby/buildkit/client"
	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/auth/authprovider"
	"github.com/tonistiigi/fsutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// DefaultConfig holds controller-wide default BuildKit connection settings.
type DefaultConfig struct {
	Address        string
	ServerName     string
	CACertPath     string
	ClientCertPath string
	ClientKeyPath  string
}

// BuildRequest contains all resolved inputs required to run a BuildKit solve.
type BuildRequest struct {
	SourceDir        string
	Context          string
	Dockerfile       string
	Target           string
	Platforms        []string
	BuildArgs        map[string]string
	Image            string
	Tags             []string
	Push             bool
	InsecureRegistry bool
	DockerConfigJSON []byte
	CacheFrom        []string
	CacheTo          []string

	BuildKitAddress    string
	BuildKitServerName string
	CACertPEM          []byte
	ClientCertPEM      []byte
	ClientKeyPEM       []byte
}

// BuildResult summarizes the outcome of a BuildKit solve.
type BuildResult struct {
	Digest string
	Images []string
}

// Builder executes container image builds from an extracted Flux source directory.
type Builder interface {
	Build(ctx context.Context, req BuildRequest) (*BuildResult, error)
}

// BuildKitBuilder implements Builder by connecting directly to a buildkitd daemon.
type BuildKitBuilder struct {
	Defaults DefaultConfig
}

// NewBuildKitBuilder creates a BuildKitBuilder with controller-level default settings.
func NewBuildKitBuilder(defaults DefaultConfig) *BuildKitBuilder {
	return &BuildKitBuilder{Defaults: defaults}
}

// Build invokes buildkitd's dockerfile.v0 frontend and exports the resulting OCI image.
func (b *BuildKitBuilder) Build(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	logger := log.FromContext(ctx)

	addr := req.BuildKitAddress
	if addr == "" {
		addr = b.Defaults.Address
	}
	if addr == "" {
		return nil, fmt.Errorf("buildkitd address is not configured (set --buildkit-address or spec.buildkit.address)")
	}

	clientOpts, cleanupTLS, err := b.buildClientOpts(req)
	if err != nil {
		return nil, err
	}
	defer cleanupTLS()

	bk, err := bkclient.New(ctx, addr, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("connect to buildkitd at %s: %w", addr, err)
	}
	defer bk.Close()

	contextDir, dockerfileDir, dockerfileName, err := resolvePaths(req.SourceDir, req.Context, req.Dockerfile)
	if err != nil {
		return nil, err
	}

	contextFS, err := fsutil.NewFS(contextDir)
	if err != nil {
		return nil, fmt.Errorf("open build context %s: %w", contextDir, err)
	}
	dockerfileFS, err := fsutil.NewFS(dockerfileDir)
	if err != nil {
		return nil, fmt.Errorf("open dockerfile directory %s: %w", dockerfileDir, err)
	}

	fullRefs := make([]string, 0, len(req.Tags))
	for _, tag := range req.Tags {
		fullRefs = append(fullRefs, fmt.Sprintf("%s:%s", req.Image, tag))
	}

	frontendAttrs := map[string]string{
		"filename": dockerfileName,
	}
	if req.Target != "" {
		frontendAttrs["target"] = req.Target
	}
	if len(req.Platforms) > 0 {
		frontendAttrs["platform"] = strings.Join(req.Platforms, ",")
	}
	for k, v := range req.BuildArgs {
		frontendAttrs["build-arg:"+k] = v
	}

	exportAttrs := map[string]string{
		"name": strings.Join(fullRefs, ","),
		"push": strconv.FormatBool(req.Push),
	}
	if req.InsecureRegistry {
		exportAttrs["registry.insecure"] = "true"
	}

	cacheImports := make([]bkclient.CacheOptionsEntry, 0, len(req.CacheFrom))
	for _, spec := range req.CacheFrom {
		entry, err := ParseCacheSpec(spec)
		if err != nil {
			return nil, fmt.Errorf("invalid cache.from entry: %w", err)
		}
		cacheImports = append(cacheImports, entry)
	}

	cacheExports := make([]bkclient.CacheOptionsEntry, 0, len(req.CacheTo))
	for _, spec := range req.CacheTo {
		entry, err := ParseCacheSpec(spec)
		if err != nil {
			return nil, fmt.Errorf("invalid cache.to entry: %w", err)
		}
		cacheExports = append(cacheExports, entry)
	}

	var attachables []session.Attachable
	if len(req.DockerConfigJSON) > 0 {
		cfg, err := config.LoadFromReader(bytes.NewReader(req.DockerConfigJSON))
		if err != nil {
			return nil, fmt.Errorf("parse dockerconfigjson secret: %w", err)
		}
		attachables = append(attachables, authprovider.NewDockerAuthProvider(authprovider.DockerAuthProviderConfig{
			AuthConfigProvider: authprovider.LoadAuthConfig(cfg),
		}))
	}

	solveOpt := bkclient.SolveOpt{
		Frontend:      "dockerfile.v0",
		FrontendAttrs: frontendAttrs,
		LocalMounts: map[string]fsutil.FS{
			"context":    contextFS,
			"dockerfile": dockerfileFS,
		},
		Exports: []bkclient.ExportEntry{
			{
				Type:  bkclient.ExporterImage,
				Attrs: exportAttrs,
			},
		},
		CacheImports: cacheImports,
		CacheExports: cacheExports,
		Session:      attachables,
	}

	statusCh := make(chan *bkclient.SolveStatus)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for st := range statusCh {
			for _, v := range st.Vertexes {
				if v.Error != "" {
					logger.Error(nil, "buildkit vertex error", "vertex", v.Name, "error", v.Error)
				} else if v.Completed != nil {
					logger.V(1).Info("buildkit vertex completed", "vertex", v.Name, "cached", v.Cached)
				}
			}
		}
	}()

	logger.Info("starting BuildKit solve", "address", addr, "images", fullRefs, "push", req.Push)
	resp, err := bk.Solve(ctx, nil, solveOpt, statusCh)
	<-doneCh
	if err != nil {
		return nil, fmt.Errorf("buildkit solve failed: %w", err)
	}

	digest := ""
	if resp != nil && resp.ExporterResponse != nil {
		digest = resp.ExporterResponse["containerimage.digest"]
	}

	return &BuildResult{
		Digest: digest,
		Images: fullRefs,
	}, nil
}

func (b *BuildKitBuilder) buildClientOpts(req BuildRequest) ([]bkclient.ClientOpt, func(), error) {
	noop := func() {}
	var opts []bkclient.ClientOpt

	serverName := req.BuildKitServerName
	if serverName == "" {
		serverName = b.Defaults.ServerName
	}

	// Per-resource TLS secret overrides controller-wide TLS certificate files.
	if len(req.CACertPEM) > 0 || len(req.ClientCertPEM) > 0 || len(req.ClientKeyPEM) > 0 {
		tlsDir, err := os.MkdirTemp("", "buildkit-tls-*")
		if err != nil {
			return nil, noop, fmt.Errorf("create temp tls dir: %w", err)
		}
		cleanup := func() { _ = os.RemoveAll(tlsDir) }

		if len(req.CACertPEM) > 0 {
			caPath := filepath.Join(tlsDir, "ca.crt")
			if err := os.WriteFile(caPath, req.CACertPEM, 0o600); err != nil {
				cleanup()
				return nil, noop, fmt.Errorf("write ca.crt: %w", err)
			}
			opts = append(opts, bkclient.WithServerConfig(serverName, caPath))
		}
		if len(req.ClientCertPEM) > 0 || len(req.ClientKeyPEM) > 0 {
			if len(req.ClientCertPEM) == 0 || len(req.ClientKeyPEM) == 0 {
				cleanup()
				return nil, noop, fmt.Errorf("buildkit TLS secret must provide both tls.crt and tls.key")
			}
			certPath := filepath.Join(tlsDir, "tls.crt")
			keyPath := filepath.Join(tlsDir, "tls.key")
			if err := os.WriteFile(certPath, req.ClientCertPEM, 0o600); err != nil {
				cleanup()
				return nil, noop, fmt.Errorf("write tls.crt: %w", err)
			}
			if err := os.WriteFile(keyPath, req.ClientKeyPEM, 0o600); err != nil {
				cleanup()
				return nil, noop, fmt.Errorf("write tls.key: %w", err)
			}
			opts = append(opts, bkclient.WithCredentials(certPath, keyPath))
		}
		return opts, cleanup, nil
	}

	if b.Defaults.CACertPath != "" {
		opts = append(opts, bkclient.WithServerConfig(serverName, b.Defaults.CACertPath))
	}
	if b.Defaults.ClientCertPath != "" && b.Defaults.ClientKeyPath != "" {
		opts = append(opts, bkclient.WithCredentials(b.Defaults.ClientCertPath, b.Defaults.ClientKeyPath))
	}
	return opts, noop, nil
}

func resolvePaths(sourceDir, contextPath, dockerfilePath string) (string, string, string, error) {
	absSource, err := filepath.Abs(sourceDir)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve source dir: %w", err)
	}

	if contextPath == "" {
		contextPath = "."
	}
	if dockerfilePath == "" {
		dockerfilePath = "Dockerfile"
	}

	contextDir := filepath.Clean(filepath.Join(absSource, contextPath))
	if !pathWithin(absSource, contextDir) {
		return "", "", "", fmt.Errorf("spec.context %q escapes source directory", contextPath)
	}
	info, err := os.Stat(contextDir)
	if err != nil || !info.IsDir() {
		return "", "", "", fmt.Errorf("build context %q is not a valid directory", contextPath)
	}

	dockerfileAbs := filepath.Clean(filepath.Join(contextDir, dockerfilePath))
	if !pathWithin(absSource, dockerfileAbs) {
		return "", "", "", fmt.Errorf("spec.dockerfile %q escapes source directory", dockerfilePath)
	}
	if _, err := os.Stat(dockerfileAbs); err != nil {
		return "", "", "", fmt.Errorf("dockerfile %q not found: %w", dockerfilePath, err)
	}

	return contextDir, filepath.Dir(dockerfileAbs), filepath.Base(dockerfileAbs), nil
}

func pathWithin(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
