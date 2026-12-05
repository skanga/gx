package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

type skillSource struct {
	target, localPath, repository, filter string
}

func skillInstallCommand(s string) bool {
	fields := strings.Fields(s)
	if len(fields) < 3 || fields[0] != "npx" && fields[0] != "bunx" {
		return false
	}
	for i := 1; i < len(fields)-1; i++ {
		if fields[i] == "skills" && fields[i+1] == "add" {
			return true
		}
		if !strings.HasPrefix(fields[i], "-") {
			break
		}
	}
	return false
}

func normalizeSkillSource(source, filter string) (string, string, error) {
	source = strings.TrimSpace(source)
	merge := func(value string) error {
		if value == "" {
			return nil
		}
		if filter != "" && filter != value {
			return errors.New("conflicting skill install filters")
		}
		filter = value
		return nil
	}
	if skillInstallCommand(source) {
		fields := strings.Fields(source)
		source = ""
		for i := 1; i < len(fields); i++ {
			word := fields[i]
			switch {
			case word == "--skill":
				i++
				if i == len(fields) {
					return "", "", errors.New("--skill requires a name")
				}
				if err := merge(fields[i]); err != nil {
					return "", "", err
				}
			case strings.HasPrefix(word, "--skill="):
				if err := merge(strings.TrimPrefix(word, "--skill=")); err != nil {
					return "", "", err
				}
			case word == "skills" || word == "add" || strings.HasPrefix(word, "-"):
			case source == "":
				source = word
			}
		}
	}
	if source == "" {
		return "", "", errors.New("install_skill requires a source")
	}
	link := source
	if strings.HasPrefix(link, "skills.sh/") {
		link = "https://" + link
	}
	if u, err := url.Parse(link); err == nil && strings.EqualFold(u.Host, "skills.sh") && (u.Scheme == "https" || u.Scheme == "http") {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 || len(parts) > 3 || !validRepoPart(parts[0]) || !validRepoPart(parts[1]) {
			return "", "", errors.New("expected skills.sh/owner/repository[/skill]")
		}
		if len(parts) == 3 {
			if err := merge(parts[2]); err != nil {
				return "", "", err
			}
		}
		source = strings.Join(parts[:2], "/")
	} else if owner, repo, ok := strings.Cut(source, "/"); ok && validRepoPart(owner) {
		if base, name, ok := strings.Cut(repo, "@"); ok && validRepoPart(base) && name != "" {
			if err := merge(name); err != nil {
				return "", "", err
			}
			source = owner + "/" + base
		}
	}
	return source, filter, nil
}

func validRepoPart(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	for i := range len(s) {
		if !alphanumeric(s[i]) && !strings.ContainsRune("._-", rune(s[i])) {
			return false
		}
	}
	return true
}

func (w *Workspace) prepareInstall(source, filter, cwd string) (*skillSource, error) {
	source, filter, err := normalizeSkillSource(source, filter)
	if err != nil {
		return nil, err
	}
	var remote, repo string
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		u, err := url.Parse(source)
		if err != nil || u.Hostname() == "" {
			return nil, errors.New("invalid skill repository URL")
		}
		remote, repo = source, path.Base(u.Path)
	} else if strings.HasPrefix(source, "git@") && strings.Contains(source, ":") {
		host, repoPath, _ := strings.Cut(source, ":")
		if !validRepoPart(strings.TrimPrefix(host, "git@")) || strings.HasPrefix(repoPath, ":") {
			return nil, errors.New("invalid SSH repository address")
		}
		remote, repo = source, path.Base(repoPath)
	} else {
		local := source
		if !filepath.IsAbs(local) && local != "~" && !strings.HasPrefix(local, "~/") {
			local = cwd + string(filepath.Separator) + local
		}
		target, err := w.localSkillSource(local)
		if err == nil {
			return &skillSource{target: target, localPath: local, filter: filter}, nil
		}
		owner, name, ok := strings.Cut(source, "/")
		if !errors.Is(err, os.ErrNotExist) || !ok || !validRepoPart(owner) || !validRepoPart(name) {
			return nil, err
		}
		remote, repo = "https://github.com/"+source+".git", name
	}
	repo = strings.TrimSuffix(repo, ".git")
	if !validSkillDirectoryName(repo) {
		return nil, errors.New("invalid skill repository name")
	}
	return &skillSource{target: remote, repository: repo, filter: filter}, nil
}

func (source *skillSource) install(ctx context.Context, w *Workspace) (string, error) {
	if source.localPath != "" {
		current, err := w.localSkillSource(source.localPath)
		if err != nil || current != source.target {
			return "", errors.New("skill source changed after preview")
		}
		return w.InstallLocalSkills(ctx, current, source.filter)
	}
	tmp, err := os.MkdirTemp("", "gx-skill-clone-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	checkout := filepath.Join(tmp, source.repository)
	cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--template=", "--", source.target, checkout)
	cmd.Dir = tmp
	cmd.Env = append(childEnvironment(), "GIT_TERMINAL_PROMPT=0")
	configureProcess(cmd)
	cmd.WaitDelay = time.Second
	// Git's progress can be large. Run drains discarded output without retaining it.
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("could not clone skill repository: %w", err)
	}
	checkout, err = filepath.EvalSymlinks(checkout)
	if err != nil {
		return "", err
	}
	return w.installSkillPack(ctx, checkout, source.target, source.filter)
}

func (w *Workspace) InstallSkills(ctx context.Context, source, filter string) (string, error) {
	request, err := w.prepareInstall(source, filter, w.Root)
	if err != nil {
		return "", err
	}
	return request.install(ctx, w)
}
