package research

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/lonegunmanb/sofa/nib/session"
)

type hostWorkspaceProbe struct {
	root string

	mu       sync.Mutex
	baseline map[string]string
}

func newHostWorkspaceProbe(root string) *hostWorkspaceProbe {
	abs, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		abs = strings.TrimSpace(root)
	}
	return &hostWorkspaceProbe{root: abs}
}

func (p *hostWorkspaceProbe) Snapshot(ctx context.Context, req session.WorkspaceProbeRequest) (session.WorkspaceSnapshot, error) {
	if p == nil || strings.TrimSpace(p.root) == "" {
		return session.WorkspaceSnapshot{}, errors.New("research: workspace probe root is required")
	}
	files, digest, err := scanWorkspace(ctx, p.root)
	if err != nil {
		return session.WorkspaceSnapshot{}, err
	}

	p.mu.Lock()
	if p.baseline == nil {
		p.baseline = files
	}
	changed := changedWorkspaceFiles(p.baseline, files)
	p.mu.Unlock()

	snap := session.WorkspaceSnapshot{
		Digest:       digest,
		ChangedFiles: changed,
	}
	if req.IncludeHandoffDetails {
		snap.DiffStat = gitOutput(ctx, p.root, "diff", "--stat")
		snap.RecentCommits = gitOutput(ctx, p.root, "log", "-n", "5", "--oneline")
		snap.StatusShort = gitOutput(ctx, p.root, "status", "--short")
		if strings.TrimSpace(snap.StatusShort) == "" && len(changed) > 0 {
			snap.StatusShort = "changed files:\n" + strings.Join(changed, "\n")
		}
	}
	return snap, nil
}

func scanWorkspace(ctx context.Context, root string) (map[string]string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	files := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && excludedWorkspaceDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		sum, err := fileSHA256(ctx, path)
		if err != nil {
			return err
		}
		files[rel] = sum
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("research: scan workspace %q: %w", root, err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	overall := sha256.New()
	for _, name := range names {
		_, _ = io.WriteString(overall, name)
		_, _ = io.WriteString(overall, "\x00")
		_, _ = io.WriteString(overall, files[name])
		_, _ = io.WriteString(overall, "\x00")
	}
	return files, hex.EncodeToString(overall.Sum(nil)), nil
}

func excludedWorkspaceDir(name string) bool {
	switch name {
	case ".git", ".nib", ".sofa", "node_modules":
		return true
	default:
		return false
	}
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := file.Read(buffer)
		if n > 0 {
			_, _ = hash.Write(buffer[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func changedWorkspaceFiles(baseline, current map[string]string) []string {
	changedSet := make(map[string]struct{})
	for name, sum := range current {
		if baseSum, ok := baseline[name]; !ok || baseSum != sum {
			changedSet[name] = struct{}{}
		}
	}
	for name := range baseline {
		if _, ok := current[name]; !ok {
			changedSet[name] = struct{}{}
		}
	}
	changed := make([]string, 0, len(changedSet))
	for name := range changedSet {
		changed = append(changed, name)
	}
	sort.Strings(changed)
	return changed
}

func gitOutput(ctx context.Context, root string, args ...string) string {
	commandArgs := append([]string{"-C", root}, args...)
	output, err := exec.CommandContext(ctx, "git", commandArgs...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}
