package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestVersionLockstep is the single-source-of-truth guard against version
// drift: it asserts that the four in-repo version surfaces agree — the VERSION
// file, the `version` var this binary reports via `automem --version`
// (overridable by goreleaser's -X main.version ldflag, but the in-source
// default must track the release), the head entry of CHANGELOG.md, and the two
// version fields web/site.json carries (`meta.content_version` bare, and the
// v-prefixed top-level `content_version` the site renders as its footer tag).
//
// web/site.json is a real fourth axis: v0.6.0 added the product site, so a
// release that bumps VERSION + main.version + CHANGELOG but forgets site.json
// would publish a site advertising a stale content_version with CI still green.
// This test closes that gap.
//
// The test locates the repo-root files via runtime.Caller so it is independent
// of the test's working directory (go test runs from the package dir).
//
// On the v0.4.0 tag this test FAILS: VERSION and main.version read 0.3.0
// while the CHANGELOG head is 0.1.0 (the v0.2.0/v0.3.0/v0.4.0 releases were
// never recorded) — proving the drift is real rather than asserted by eye.
func TestVersionLockstep(t *testing.T) {
	repoRoot, err := repoRootFromCaller()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	versionFile, err := readFileTrimmed(filepath.Join(repoRoot, "VERSION"))
	if err != nil {
		t.Fatalf("read VERSION: %v", err)
	}
	changelogHead, err := changelogHeadVersion(filepath.Join(repoRoot, "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG head: %v", err)
	}
	siteMeta, siteTop, err := siteVersionSurfaces(filepath.Join(repoRoot, "web", "site.json"))
	if err != nil {
		t.Fatalf("read web/site.json: %v", err)
	}

	// version is the package var main.go bakes in (mirrored by goreleaser's
	// -X main.version at release time). A `go build` from source reports it
	// verbatim, so it must track the VERSION file.
	if version != versionFile {
		t.Errorf("version drift: main.version = %q but VERSION file = %q (a `go build` from source reports the wrong version)", version, versionFile)
	}
	if version != changelogHead {
		t.Errorf("version drift: main.version = %q but CHANGELOG head = %q (the changelog a reader opens is behind the shipped code)", version, changelogHead)
	}
	if versionFile != changelogHead {
		t.Errorf("version drift: VERSION file = %q but CHANGELOG head = %q", versionFile, changelogHead)
	}
	if siteMeta != versionFile {
		t.Errorf("version drift: web/site.json meta.content_version = %q but VERSION file = %q (the published site advertises a stale version)", siteMeta, versionFile)
	}
	if siteTop != "v"+versionFile {
		t.Errorf("version drift: web/site.json content_version = %q but VERSION file = %q (the site footer tag is stale)", siteTop, versionFile)
	}
}

// siteVersionSurfaces returns the two version fields web/site.json carries:
// meta.content_version (the bare "0.7.0" form) and the top-level
// content_version (the v-prefixed footer tag).
func siteVersionSurfaces(path string) (meta, top string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	var site struct {
		Meta struct {
			ContentVersion string `json:"content_version"`
		} `json:"meta"`
		ContentVersion string `json:"content_version"`
	}
	if err := json.Unmarshal(data, &site); err != nil {
		return "", "", fmt.Errorf("parse %s: %w", path, err)
	}
	return site.Meta.ContentVersion, site.ContentVersion, nil
}

// repoRootFromCaller resolves the repository root from this test file's
// location (cmd/automem/version_test.go -> repo root three dirs up), so the
// test is robust regardless of the working directory go test uses.
func repoRootFromCaller() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("version: runtime.Caller unavailable")
	}
	// cmd/automem/version_test.go -> repo root is three directories up:
	// version_test.go -> cmd/automem -> cmd -> <repo root>.
	return filepath.Dir(filepath.Dir(filepath.Dir(file))), nil
}

// TestChangelogLinkReferences guards the changelog's link hygiene: every
// released `## [X.Y.Z]` heading needs a matching `[X.Y.Z]:` reference
// definition, and the `[Unreleased]` reference must compare from the newest
// released tag. v0.6.0 shipped with neither — the 0.6.0 heading rendered as
// literal text on GitHub, and `[Unreleased]` still diffed from v0.5.0,
// re-including the released commits.
func TestChangelogLinkReferences(t *testing.T) {
	repoRoot, err := repoRootFromCaller()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	data, err := readFileTrimmed(filepath.Join(repoRoot, "CHANGELOG.md"))
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}

	refs := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\[([^\]]+)\]:\s*(\S+)`).FindAllStringSubmatch(data, -1) {
		refs[m[1]] = m[2]
	}

	var released []string
	for _, m := range regexp.MustCompile(`(?m)^##\s*\[([^\]]+)\]`).FindAllStringSubmatch(data, -1) {
		v := strings.TrimSpace(m[1])
		if v == "Unreleased" {
			continue
		}
		released = append(released, v)
		if _, ok := refs[v]; !ok {
			t.Errorf("CHANGELOG.md has a `## [%s]` heading but no `[%s]:` link reference", v, v)
		}
	}
	if len(released) == 0 {
		t.Fatal("CHANGELOG.md has no released `## [x.y.z]` heading")
	}

	unreleased, ok := refs["Unreleased"]
	if !ok {
		t.Fatal("CHANGELOG.md has no `[Unreleased]:` reference")
	}
	// released[0] is the newest entry — Keep a Changelog lists newest first.
	if want := "compare/v" + released[0] + "...HEAD"; !strings.HasSuffix(unreleased, want) {
		t.Errorf("CHANGELOG.md [Unreleased] must compare from the newest release: want suffix %q, got %q", want, unreleased)
	}
}

// changelogHeadVersion parses a Keep a Changelog file and returns the version
// of the first released `## [X.Y.Z]` heading — the head of the changelog,
// skipping the `## [Unreleased]` section that sits above it.
func changelogHeadVersion(path string) (string, error) {
	data, err := readFileTrimmed(path)
	if err != nil {
		return "", err
	}
	heading := regexp.MustCompile(`(?m)^##\s*\[([^\]]+)\]`)
	matches := heading.FindAllStringSubmatch(data, -1)
	if len(matches) == 0 {
		return "", errors.New("version: no `## [x.y.z]` heading found in CHANGELOG.md")
	}
	for _, m := range matches {
		ver := strings.TrimSpace(m[1])
		if ver == "Unreleased" {
			continue
		}
		return ver, nil
	}
	return "", errors.New("version: CHANGELOG.md has only an Unreleased section")
}

// readFileTrimmed reads a file and returns its content with surrounding
// whitespace trimmed (the VERSION file and CHANGELOG head comparison should
// not be thrown by a trailing newline).
func readFileTrimmed(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
