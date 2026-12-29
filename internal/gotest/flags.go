package gotest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func parseBuildTags(goflags string) []string {
	tokens, err := splitGOFLAGS(goflags)
	if err != nil {
		return nil
	}
	var tags []string
	for _, arg := range tokens {
		value, ok := strings.CutPrefix(arg, "-tags=")
		if !ok {
			value, ok = strings.CutPrefix(arg, "--tags=")
		}
		if !ok {
			continue
		}
		// Match cmd/go/internal/work/build.go (*tagsFlag).Set:
		// space or single quote uses quoted.Split; otherwise comma-split.
		if strings.ContainsAny(value, " '") {
			parsed, err := splitGOFLAGS(value)
			if err != nil {
				return nil
			}
			tags = parsed
			continue
		}
		tags = nil
		for t := range strings.SplitSeq(value, ",") {
			if t != "" {
				tags = append(tags, t)
			}
		}
	}
	return tags
}

// formatBuildTags encodes tags for `go -tags` without splitting literal commas.
func formatBuildTags(tags []string) string {
	for _, t := range tags {
		if strings.Contains(t, ",") {
			if len(tags) == 1 {
				return t + " "
			}
			return strings.Join(tags, " ")
		}
	}
	return strings.Join(tags, ",")
}

// PackageFiles asks the target Go toolchain which files the build will use.
func PackageFiles(ctx context.Context, dir string, tags []string) (domain.PackageFiles, error) {
	args := []string{"list", "-e", "-json"}
	if len(tags) > 0 {
		args = append(args, "-tags", formatBuildTags(tags))
	}
	cmd := commandContext(ctx, "go", append(args, ".")...)
	cmd.Dir = dir
	var p domain.PackageFiles
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return p, ctx.Err()
	}
	if err != nil {
		return p, fmt.Errorf("list package in %s: %w", dir, err)
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return p, fmt.Errorf("read package metadata for %s: %w", dir, err)
	}
	if p.Dir == "" {
		return p, domain.Wrap(domain.ErrBuildFailed, "no package metadata for %s", dir)
	}
	return p, nil
}

// TargetEnv reads GOFLAGS build tags and GOVERSION in one `go env -json` call.
// ok is false when the query failed or was cancelled.
func TargetEnv(ctx context.Context, dir string) (tags []string, goVersion string, ok bool) {
	cmd := commandContext(ctx, "go", "env", "-json", "GOFLAGS", "GOVERSION")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return nil, "", false
	}
	var env struct {
		GOFLAGS   string `json:"GOFLAGS"`
		GOVERSION string `json:"GOVERSION"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, "", false
	}
	return parseBuildTags(env.GOFLAGS), strings.TrimSpace(env.GOVERSION), true
}
