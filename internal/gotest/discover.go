package gotest

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"strings"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/policy"
)

// Discover lists test functions in source order.
//
// `go test -json -list '.*'` prints them in file/declaration order while
// reporting structured build-fail vs package-level fail events, so a TestMain
// panic/exit is never confused with a build failure or a clean empty package.
func (e *Exec) Discover(ctx context.Context, pkgDir string) ([]domain.TestID, error) {
	ctx, release, lerr := policy.Locked(ctx, pkgDir)
	if lerr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, domain.Wrap(domain.ErrInternal, "could not acquire lock: %v", lerr)
	}
	defer release()

	cmd := commandContext(ctx, e.goBin(), "test", "-json", "-list", ".*", ".")
	cmd.Dir = pkgDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	parsed, parseErr := parseDiscoverJSON(stdout.Bytes())

	if runErr != nil {
		if parsed.buildFailed || !parsed.sawJSON {
			detail := cmp.Or(
				strings.TrimSpace(parsed.buildOutput),
				strings.TrimSpace(stderr.String()),
				strings.TrimSpace(parsed.pkgOutput),
				runErr.Error(),
			)
			return nil, domain.Wrap(domain.ErrBuildFailed, "%s could not be listed: %s",
				pkgDir, firstLines(detail, 3))
		}
		if parseErr != nil {
			return nil, domain.Wrap(domain.ErrIncomplete, "%s could not parse test list: %v", pkgDir, parseErr)
		}
		// A TestMain that prints the test list and then exits non-zero still
		// yields valid test names; preserve compatibility when tests were listed.
		if len(parsed.names) == 0 {
			detail := cmp.Or(
				strings.TrimSpace(parsed.pkgOutput),
				strings.TrimSpace(stderr.String()),
				runErr.Error(),
			)
			return nil, domain.Wrap(domain.ErrPackageFailed, "%s failed before listing its tests: %s",
				pkgDir, firstLines(detail, 3))
		}
	} else if parseErr != nil {
		return nil, domain.Wrap(domain.ErrIncomplete, "%s could not parse test list: %v", pkgDir, parseErr)
	}

	if len(parsed.names) == 0 {
		return nil, nil
	}

	importPath := parsed.importPath
	if importPath == "" {
		var err error
		importPath, err = e.importPath(ctx, pkgDir)
		if err != nil {
			return nil, err
		}
	}

	tests := make([]domain.TestID, 0, len(parsed.names))
	for _, name := range parsed.names {
		tests = append(tests, domain.TestID{Package: importPath, Name: name})
	}
	return tests, nil
}

type discoverResult struct {
	importPath  string
	names       []string
	buildFailed bool
	sawJSON     bool
	sawTerminal bool
	buildOutput string
	pkgOutput   string
}

func parseDiscoverJSON(data []byte) (discoverResult, error) {
	var out discoverResult
	var buildBuf, pkgBuf strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), maxEventLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			event
			FailedBuild string `json:"FailedBuild"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return out, fmt.Errorf("malformed test2json record: %w", err)
		}
		out.sawJSON = true
		if ev.Package != "" && out.importPath == "" {
			out.importPath = ev.Package
		}
		switch ev.Action {
		case "build-fail":
			out.buildFailed = true
		case "build-output":
			buildBuf.WriteString(ev.Output)
		case "pass", "skip":
			if ev.Test == "" {
				out.sawTerminal = true
			}
		case "fail":
			if ev.Test == "" {
				out.sawTerminal = true
			}
			if ev.FailedBuild != "" {
				out.buildFailed = true
			}
		case "output":
			if ev.Test != "" {
				continue
			}
			pkgBuf.WriteString(ev.Output)
			trimmed := strings.TrimSpace(ev.Output)
			if strings.HasPrefix(trimmed, "Test") && token.IsIdentifier(trimmed) {
				out.names = append(out.names, trimmed)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return out, fmt.Errorf("read test2json stream: %w", err)
	}
	if !out.sawJSON {
		return out, errors.New("no test2json records")
	}
	if !out.buildFailed && !out.sawTerminal {
		return out, errors.New("incomplete test2json stream: missing package terminal event")
	}
	out.buildOutput = buildBuf.String()
	out.pkgOutput = pkgBuf.String()
	return out, nil
}

// importPath resolves the module import path for a directory, so TestID carries
// a stable identity (":" in a capsule must not depend on the caller's cwd).
func (e *Exec) importPath(ctx context.Context, pkgDir string) (string, error) {
	cmd := commandContext(ctx, e.goBin(), "list", "-f", "{{.ImportPath}}", ".")
	cmd.Dir = pkgDir
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", domain.Wrap(domain.ErrBuildFailed, "%s import path could not be resolved", pkgDir)
	}
	return strings.TrimSpace(string(out)), nil
}
