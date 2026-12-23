package runner

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zzz/agent-scheduler/internal/model"
)

// ExpandPath expands a leading ~ or ~/ using the current user's home directory.
func ExpandPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return p
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// BuildArgs constructs the `pi` CLI arguments for executing a scheduled job in JSON mode.
func BuildArgs(job *model.Job) []string {
	args := []string{"--mode", "json"}

	if m := strings.TrimSpace(job.Model); m != "" {
		args = append(args, "--model", m)
	}
	if t := strings.TrimSpace(job.Thinking); t != "" {
		args = append(args, "--thinking", t)
	}
	if sp := strings.TrimSpace(job.AppendSystemPrompt); sp != "" {
		args = append(args, "--append-system-prompt", sp)
	}
	for _, sk := range job.Skills {
		sk = strings.TrimSpace(sk)
		if sk != "" {
			args = append(args, "--skill", ExpandPath(sk))
		}
	}
	if tools := strings.TrimSpace(job.Tools); tools != "" {
		args = append(args, "--tools", tools)
	}
	if xtools := strings.TrimSpace(job.ExcludeTools); xtools != "" {
		args = append(args, "--exclude-tools", xtools)
	}
	if job.NoSession {
		args = append(args, "--no-session")
	}
	if job.ApproveProject {
		args = append(args, "--approve")
	}
	for _, extra := range job.ExtraArgs {
		if extra != "" {
			args = append(args, extra)
		}
	}

	args = append(args, "--", job.Prompt)
	return args
}

// PiVersion returns the installed Pi version string.
func PiVersion(ctx context.Context, piBin string) (string, error) {
	cmd := exec.CommandContext(ctx, piBin, "--version")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pi --version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ListModels queries `pi --list-models` and parses the tabular model catalog.
func ListModels(ctx context.Context, piBin string) ([]model.PiModel, error) {
	cmd := exec.CommandContext(ctx, piBin, "--list-models")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("pi --list-models: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("pi --list-models: %w", err)
	}

	var models []model.PiModel
	sc := bufio.NewScanner(&stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(fields[0], "provider") && strings.EqualFold(fields[1], "model") {
			continue
		}
		pm := model.PiModel{
			Provider: fields[0],
			Model:    fields[1],
			ID:       fields[0] + "/" + fields[1],
		}
		if len(fields) >= 3 {
			pm.Context = fields[2]
		}
		if len(fields) >= 4 {
			pm.MaxOut = fields[3]
		}
		if len(fields) >= 5 {
			pm.Thinking = strings.EqualFold(fields[4], "yes") || strings.EqualFold(fields[4], "true")
		}
		if len(fields) >= 6 {
			pm.Images = strings.EqualFold(fields[5], "yes") || strings.EqualFold(fields[5], "true")
		}
		models = append(models, pm)
	}
	return models, nil
}
