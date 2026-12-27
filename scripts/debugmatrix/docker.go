package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/scripts/shared"
)

//go:embed docker/Dockerfile.*
var dockerfiles embed.FS

const (
	baseImagePrefix    = "llm-router-debug-matrix-base"
	harnessImagePrefix = "llm-router-debug-matrix-"
)

type dockerEnvironment struct {
	Host        string
	ServerInfo  string
	Arch        string
	BaseImage   string
	Images      map[string]string
	CLIVersions map[string]string
	RunID       string

	mu         sync.Mutex
	containers map[string]bool
}

func resolveDockerHost(ctx context.Context, explicit string, router *routerClient) (string, string, string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", "", "", errors.New("docker CLI is not installed on PATH")
	}
	candidates := []string{}
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	if envHost := strings.TrimSpace(os.Getenv("DOCKER_HOST")); envHost != "" {
		candidates = append(candidates, envHost)
	}
	// Prefer the running router's local Docker endpoint over an arbitrary
	// default CLI context (which may point at a remote SSH host).
	if router != nil {
		if connection, err := router.dockerConnection(ctx); err == nil {
			endpoint := strings.TrimSpace(connection.Endpoint)
			if isDirectRouterDockerEndpoint(endpoint, connection) {
				candidates = append(candidates, endpoint)
			}
		}
	}
	// Empty host lets Docker CLI use its configured default context.
	candidates = append(candidates, "")

	seen := map[string]bool{}
	var lastErr error
	for _, host := range candidates {
		if seen[host] {
			continue
		}
		seen[host] = true
		info, arch, err := probeDockerHost(ctx, host)
		if err == nil {
			return host, info, arch, nil
		}
		lastErr = err
	}
	return "", "", "", fmt.Errorf("no reachable Docker daemon found: %w", lastErr)
}

func isDirectRouterDockerEndpoint(endpoint string, connection routerDockerConnection) bool {
	if endpoint == "" || connection.HasTLSCA || connection.HasTLSCertificate || connection.HasTLSKey || connection.HasSSHPrivateKey {
		return false
	}
	if strings.HasPrefix(endpoint, "unix://") {
		return true
	}
	if strings.HasPrefix(endpoint, "tcp://127.0.0.1:") || strings.HasPrefix(endpoint, "tcp://localhost:") || strings.HasPrefix(endpoint, "tcp://[::1]:") {
		return true
	}
	return false
}

func probeDockerHost(ctx context.Context, host string) (string, string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := dockerArgs(host, "info", "--format", "{{.OperatingSystem}} | {{.OSType}} | {{.Architecture}} | Server={{.ServerVersion}}")
	command := exec.CommandContext(probeCtx, "docker", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return "", "", fmt.Errorf("docker (%s): %w: %s", displayDockerHost(host), err, strings.TrimSpace(string(output)))
	}
	line := strings.TrimSpace(string(output))
	parts := strings.Split(line, "|")
	arch := "amd64"
	if len(parts) >= 3 {
		switch strings.TrimSpace(parts[2]) {
		case "x86_64", "amd64":
			arch = "amd64"
		case "aarch64", "arm64":
			arch = "arm64"
		default:
			arch = strings.TrimSpace(parts[2])
		}
	}
	return line, arch, nil
}

func displayDockerHost(host string) string {
	if host == "" {
		return "default-context"
	}
	return host
}

func dockerArgs(host string, rest ...string) []string {
	if host == "" {
		return rest
	}
	return append([]string{"-H", host}, rest...)
}

func (d *dockerEnvironment) command(ctx context.Context, rest ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "docker", dockerArgs(d.Host, rest...)...)
	command.Env = append(os.Environ(), "DOCKER_BUILDKIT=0")
	return command
}

func buildMatrixAgent(ctx context.Context, scriptsDir, arch string) ([]byte, error) {
	tempFile, err := os.CreateTemp("", "debug-matrix-agent-*")
	if err != nil {
		return nil, err
	}
	outputPath := tempFile.Name()
	tempFile.Close()
	defer os.Remove(outputPath)

	command := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", outputPath, "./debugmatrix/agent")
	command.Dir = scriptsDir
	command.Env = append(shared.EnvWithoutGowork(),
		"GOWORK=off",
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOARCH="+arch,
	)
	output, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("build matrix-agent linux/%s: %w\n%s", arch, err, strings.TrimSpace(string(output)))
	}
	return os.ReadFile(outputPath)
}

func (d *dockerEnvironment) imageExists(ctx context.Context, tag string) bool {
	command := d.command(ctx, "image", "inspect", tag)
	return command.Run() == nil
}

func buildTarContext(files map[string]struct {
	data []byte
	mode int64
}) (*bytes.Buffer, error) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for name, entry := range files {
		header := &tar.Header{
			Name: name,
			Mode: entry.mode,
			Size: int64(len(entry.data)),
		}
		if err := writer.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := writer.Write(entry.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return &buffer, nil
}

func hashHex(parts ...[]byte) string {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write(part)
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))[:12]
}

func (d *dockerEnvironment) buildImage(ctx context.Context, tag string, tarContext *bytes.Buffer, buildArgs map[string]string, noCache bool) error {
	args := []string{"build", "-t", tag, "-f", "Dockerfile"}
	if noCache {
		args = append(args, "--no-cache")
	}
	for key, value := range buildArgs {
		args = append(args, "--build-arg", key+"="+value)
	}
	args = append(args, "-")

	command := d.command(ctx, args...)
	command.Stdin = bytes.NewReader(tarContext.Bytes())
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		return fmt.Errorf("docker build %s: %w\n%s", tag, err, tailLines(output.String(), 40))
	}
	return nil
}

func (d *dockerEnvironment) ensureImages(ctx context.Context, scriptsDir string, harnesses []string, versions map[string]string, noSkip bool) error {
	shared.Stepf("Cross-compiling matrix-agent for linux/%s...", d.Arch)
	agentBinary, err := buildMatrixAgent(ctx, scriptsDir, d.Arch)
	if err != nil {
		return err
	}
	baseDockerfile, err := dockerfiles.ReadFile("docker/Dockerfile.base")
	if err != nil {
		return err
	}
	baseTag := fmt.Sprintf("%s:%s-%s", baseImagePrefix, d.Arch, hashHex(baseDockerfile, agentBinary))
	if noSkip || !d.imageExists(ctx, baseTag) {
		shared.Stepf("Building base image %s...", baseTag)
		contextTar, err := buildTarContext(map[string]struct {
			data []byte
			mode int64
		}{
			"Dockerfile":   {data: baseDockerfile, mode: 0o644},
			"matrix-agent": {data: agentBinary, mode: 0o755},
		})
		if err != nil {
			return err
		}
		if err := d.buildImage(ctx, baseTag, contextTar, nil, noSkip); err != nil {
			return err
		}
	}
	d.BaseImage = baseTag
	d.Images = map[string]string{}
	d.CLIVersions = map[string]string{}

	for _, harness := range harnesses {
		version := versions[harness]
		if version == "" {
			version = "latest"
		}
		dockerfile, err := dockerfiles.ReadFile("docker/Dockerfile." + harness)
		if err != nil {
			return err
		}
		tag := fmt.Sprintf("%s%s:%s-%s", harnessImagePrefix, harness, d.Arch, hashHex([]byte(baseTag), dockerfile, []byte(version)))
		if noSkip || !d.imageExists(ctx, tag) {
			shared.Stepf("Building harness image %s (version=%s)...", tag, version)
			contextTar, err := buildTarContext(map[string]struct {
				data []byte
				mode int64
			}{
				"Dockerfile": {data: dockerfile, mode: 0o644},
			})
			if err != nil {
				return err
			}
			if err := d.buildImage(ctx, tag, contextTar, map[string]string{
				"BASE_IMAGE":  baseTag,
				"CLI_VERSION": version,
			}, noSkip); err != nil {
				return err
			}
		}
		d.Images[harness] = tag
	}
	return nil
}

func (d *dockerEnvironment) setCLIVersion(harness, version string) {
	if version == "" {
		return
	}
	d.mu.Lock()
	if d.CLIVersions[harness] == "" || d.CLIVersions[harness] == "unknown" {
		d.CLIVersions[harness] = version
	}
	d.mu.Unlock()
}

func (d *dockerEnvironment) getCLIVersion(harness string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if version := d.CLIVersions[harness]; version != "" {
		return version
	}
	return "unknown"
}

type containerHandle struct {
	ID      string
	Name    string
	Secret  string
	Agent   *agentClient
	env     *dockerEnvironment
	removed bool
}

func (d *dockerEnvironment) startContainer(ctx context.Context, harness, labelSlug, proxyAddr string) (*containerHandle, error) {
	imageTag, ok := d.Images[harness]
	if !ok {
		return nil, fmt.Errorf("no built image for harness %q", harness)
	}
	secretBytes := make([]byte, 16)
	if _, err := rand.Read(secretBytes); err != nil {
		return nil, err
	}
	secret := hex.EncodeToString(secretBytes)
	suffix := secret[:8]
	name := fmt.Sprintf("llmr-dm-%s-%s", sanitizeSlug(labelSlug), suffix)

	command := d.command(ctx,
		"run", "-d", "--init",
		"--name", name,
		"--label", "llm-router.debug-matrix=true",
		"--label", "llm-router.debug-matrix.run="+d.RunID,
		"-e", "MATRIX_AGENT_SECRET="+secret,
		"-p", "127.0.0.1::18080",
		imageTag,
	)
	output, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker run %s: %w: %s", imageTag, err, strings.TrimSpace(string(output)))
	}
	containerID := strings.TrimSpace(string(output))
	d.mu.Lock()
	d.containers[containerID] = true
	d.mu.Unlock()

	handle := &containerHandle{
		ID:     containerID,
		Name:   name,
		Secret: secret,
		env:    d,
	}

	port, err := d.publishedControlPort(ctx, containerID)
	if err != nil {
		handle.Remove()
		return nil, err
	}
	dialHost := dockerDialHostname(d.Host)
	agentAddr := net.JoinHostPort(dialHost, port)
	agent, err := connectAgentTCP(ctx, agentAddr, secret, proxyAddr)
	if err != nil {
		handle.Remove()
		return nil, err
	}
	handle.Agent = agent
	return handle, nil
}

func (d *dockerEnvironment) publishedControlPort(ctx context.Context, containerID string) (string, error) {
	command := d.command(ctx, "port", containerID, "18080/tcp")
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker port %s: %w: %s", containerID[:min(12, len(containerID))], err, strings.TrimSpace(string(output)))
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		_, port, err := net.SplitHostPort(line)
		if err == nil && port != "" {
			return port, nil
		}
	}
	return "", fmt.Errorf("no published port found for container %s: %q", containerID[:min(12, len(containerID))], strings.TrimSpace(string(output)))
}

func dockerDialHostname(dockerHost string) string {
	if dockerHost == "" {
		return "127.0.0.1"
	}
	parsed, err := url.Parse(dockerHost)
	if err != nil || parsed.Scheme != "tcp" {
		return "127.0.0.1"
	}
	host := parsed.Hostname()
	if host == "" || host == "0.0.0.0" {
		return "127.0.0.1"
	}
	return host
}

func (h *containerHandle) Remove() {
	if h == nil || h.removed {
		return
	}
	h.removed = true
	if h.Agent != nil {
		_ = h.Agent.Close()
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = h.env.command(cleanupCtx, "rm", "-f", h.ID).Run()
	h.env.mu.Lock()
	delete(h.env.containers, h.ID)
	h.env.mu.Unlock()
}

func (d *dockerEnvironment) CleanupAll() {
	d.mu.Lock()
	ids := make([]string, 0, len(d.containers))
	for id := range d.containers {
		ids = append(ids, id)
	}
	d.containers = map[string]bool{}
	d.mu.Unlock()
	for _, id := range ids {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = d.command(cleanupCtx, "rm", "-f", id).Run()
		cancel()
	}
}

func tailLines(text string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) <= maxLines {
		return strings.TrimSpace(text)
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}

func resolveScriptsDir() (string, error) {
	root, err := shared.RootDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "scripts"), nil
}
