package providers

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// zenProjectID follows the standalone gateway's project identity order:
// Git origin, cached ID, root commit, then a directory hash. Mercurial uses
// its cached ID, root changeset, or directory hash.
func zenProjectID() string {
	directory, err := os.Getwd()
	if err != nil {
		return "global"
	}
	return zenProjectIDForDirectory(directory)
}

func zenProjectIDForDirectory(directory string) string {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return "global"
	}
	directory = filepath.Clean(directory)
	projectDirectory, marker := directory, ""
	for current := directory; ; current = filepath.Dir(current) {
		if _, err := os.Stat(filepath.Join(current, ".git")); err == nil {
			projectDirectory, marker = current, ".git"
			break
		}
		if _, err := os.Stat(filepath.Join(current, ".hg")); err == nil {
			projectDirectory, marker = current, ".hg"
			break
		}
		if parent := filepath.Dir(current); parent == current {
			break
		}
	}
	switch marker {
	case ".git":
		return zenGitProjectID(projectDirectory)
	case ".hg":
		return zenHGProjectID(projectDirectory)
	default:
		return zenDirectoryProjectID(projectDirectory)
	}
}

func zenDirectoryProjectID(directory string) string {
	return zenProjectHash("directory:" + directory)
}

func zenGitProjectID(root string) string {
	if remote, ok := zenProjectCommand("git", root, "remote", "get-url", "origin"); ok {
		if normalized, valid := zenNormalizeGitRemote(remote); valid {
			return zenProjectHash("git-remote:" + normalized)
		}
	}
	commonDirectory := root
	if path, ok := zenProjectCommand("git", root, "rev-parse", "--git-common-dir"); ok {
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		commonDirectory = filepath.Clean(path)
	}
	if cached := zenCachedProjectID(filepath.Join(commonDirectory, "opencode")); cached != "" {
		return cached
	}
	if commits, ok := zenProjectCommand("git", root, "rev-list", "--max-parents=0", "HEAD"); ok {
		roots := strings.Fields(commits)
		if len(roots) > 0 {
			sort.Strings(roots)
			return roots[0]
		}
	}
	canonical := root
	gitDirectory := ""
	if path, ok := zenProjectCommand("git", root, "rev-parse", "--absolute-git-dir"); ok {
		gitDirectory = filepath.Clean(path)
	}
	if gitDirectory != "" && gitDirectory != commonDirectory {
		if worktrees, ok := zenProjectCommand("git", root, "worktree", "list", "--porcelain"); ok {
			for _, line := range strings.Split(worktrees, "\n") {
				if !strings.HasPrefix(line, "worktree ") {
					continue
				}
				candidate := filepath.Clean(strings.TrimPrefix(line, "worktree "))
				if candidateGitDirectory, found := zenProjectCommand("git", candidate, "rev-parse", "--absolute-git-dir"); found && filepath.Clean(candidateGitDirectory) == commonDirectory {
					canonical = candidate
					break
				}
			}
		}
	}
	return zenDirectoryProjectID(canonical)
}

func zenHGProjectID(root string) string {
	if cached := zenCachedProjectID(filepath.Join(root, ".hg", "opencode")); cached != "" {
		return cached
	}
	if roots, ok := zenProjectCommand("hg", root, "log", "-r", "roots(all())", "-T", "{node}\n"); ok {
		commits := strings.Fields(roots)
		if len(commits) > 0 {
			sort.Strings(commits)
			return commits[0]
		}
	}
	return zenDirectoryProjectID(root)
}

func zenProjectCommand(binary, directory string, args ...string) (string, bool) {
	if binary != "git" && binary != "hg" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, append([]string{"-C", directory}, args...)...)
	output, err := command.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(output)), true
}

func zenCachedProjectID(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(data))
	if id == "" || strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return ""
	}
	return id
}

func zenNormalizeGitRemote(remote string) (string, bool) {
	value := strings.TrimSpace(remote)
	if value == "" {
		return "", false
	}
	parsed, err := url.Parse(value)
	if err == nil && parsed.Scheme != "" {
		if strings.EqualFold(parsed.Scheme, "file") {
			return "", false
		}
		return zenNormalizedGitParts(parsed.Hostname(), parsed.EscapedPath())
	}
	colon := strings.IndexByte(value, ':')
	if colon < 0 || strings.Contains(value[:colon], "/") {
		return "", false
	}
	host := value[:colon]
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		host = host[at+1:]
	}
	return zenNormalizedGitParts(host, value[colon+1:])
}

func zenNormalizedGitParts(host, name string) (string, bool) {
	name = strings.TrimLeft(name, "/")
	name = strings.TrimSuffix(name, "/")
	name = strings.TrimSuffix(name, ".git")
	name = strings.TrimRight(name, "/")
	host = strings.ToLower(host)
	if host == "" || name == "" {
		return "", false
	}
	return host + "/" + name, true
}

func zenProjectHash(value string) string {
	hash := sha1.Sum([]byte(value))
	return hex.EncodeToString(hash[:])
}
