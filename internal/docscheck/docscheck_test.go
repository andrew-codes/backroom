// Package docscheck holds test-only checks over the installable agent guides.
package docscheck

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var (
	repoRoot = filepath.Join("..", "..")
	skills   = []string{"test-desktop-app", "parallel-guests", "teardown", "author-config"}
	// Only inline links are checked; reference-style links are not.
	inlineLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func withoutFences(s string) string {
	var out []string
	in := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			in = !in
			continue
		}
		if !in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func guideFiles(t *testing.T) []string {
	t.Helper()
	files := []string{filepath.Join(repoRoot, "llms.txt")}
	err := filepath.WalkDir(filepath.Join(repoRoot, "installable_skills"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestGuideLinksResolve(t *testing.T) {
	for _, f := range guideFiles(t) {
		for _, m := range inlineLink.FindAllStringSubmatch(withoutFences(read(t, f)), -1) {
			u := m[1]
			if strings.Contains(u, "://") || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "mailto:") {
				continue
			}
			target := strings.SplitN(u, "#", 2)[0]
			if _, err := os.Stat(filepath.Join(filepath.Dir(f), target)); err != nil {
				t.Errorf("%s links to %q, which does not resolve", f, target)
			}
		}
	}
}

func TestGuidesHaveNoEmDash(t *testing.T) {
	for _, f := range guideFiles(t) {
		if strings.Contains(read(t, f), "—") {
			t.Errorf("%s contains an em dash", f)
		}
	}
}

func TestSkillsAreComplete(t *testing.T) {
	for _, name := range skills {
		dir := filepath.Join(repoRoot, "installable_skills", name)
		s := read(t, filepath.Join(dir, "SKILL.md"))
		rest, ok := strings.CutPrefix(s, "---\n")
		if !ok {
			t.Errorf("%s/SKILL.md: missing front matter", name)
			continue
		}
		fm, _, ok := bytes.Cut([]byte(rest), []byte("\n---"))
		if !ok {
			t.Errorf("%s/SKILL.md: unterminated front matter", name)
			continue
		}
		var meta struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal(fm, &meta); err != nil {
			t.Errorf("%s/SKILL.md: front matter is not valid YAML: %v", name, err)
			continue
		}
		if meta.Name != "backroom-"+name {
			t.Errorf("%s/SKILL.md: name = %q, want backroom-%s", name, meta.Name, name)
		}
		if strings.TrimSpace(meta.Description) == "" {
			t.Errorf("%s/SKILL.md: description is empty", name)
		}
	}
}

// repoPath matches a repo-relative path a skill must not name, because the
// path does not exist once only the skill's own directory is installed.
var repoPath = regexp.MustCompile(`(^|[^A-Za-z0-9_./-])(docs|scripts|agent-docs|installable_skills)/`)

// TestSkillsAreSelfContained fails when a file inside a skill directory links
// outside that directory or names a repo path. The `skills` package copies
// only the skill's own directory, so such a reference breaks after install.
func TestSkillsAreSelfContained(t *testing.T) {
	for _, name := range skills {
		dir := filepath.Join(repoRoot, "installable_skills", name)
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			text := read(t, p)
			for _, m := range inlineLink.FindAllStringSubmatch(text, -1) {
				u := m[1]
				if strings.Contains(u, "://") || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "mailto:") {
					continue
				}
				rel, err := filepath.Rel(dir, filepath.Join(filepath.Dir(p), strings.SplitN(u, "#", 2)[0]))
				if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					t.Errorf("%s links to %q, which resolves outside the skill directory", p, u)
				}
			}
			// Absolute URLs may name repo paths (they point at GitHub); drop them first.
			for i, line := range strings.Split(withoutURLs(text), "\n") {
				if m := repoPath.FindStringSubmatch(line); m != nil {
					t.Errorf("%s:%d names the repo path %q, which is not installed with the skill", p, i+1, m[2]+"/")
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

var urlRe = regexp.MustCompile(`[a-z]+://[^\s)>\x60]+`)

func withoutURLs(s string) string { return urlRe.ReplaceAllString(s, "") }

// TestSkillVerifiedOnMatchesReadme keeps each skill's own Verified on row
// identical to the repo-level table in installable_skills/README.md.
func TestSkillVerifiedOnMatchesReadme(t *testing.T) {
	readme := read(t, filepath.Join(repoRoot, "installable_skills", "README.md"))
	want := map[string]string{}
	for _, line := range strings.Split(readme, "\n") {
		cells := strings.SplitN(line, " | ", 2)
		if len(cells) == 2 && strings.HasPrefix(cells[0], "| ") {
			want[strings.TrimPrefix(cells[0], "| ")] = "| " + cells[1]
		}
	}
	for _, name := range skills {
		row, ok := want[name]
		if !ok {
			t.Errorf("README.md has no Verified on row for %s", name)
			continue
		}
		s := read(t, filepath.Join(repoRoot, "installable_skills", name, "SKILL.md"))
		if !strings.Contains(s, "\n## Verified on\n") {
			t.Errorf("%s/SKILL.md: missing a Verified on section", name)
		}
		if !strings.Contains(s, "\n"+row+"\n") && !strings.HasSuffix(s, "\n"+row) {
			t.Errorf("%s/SKILL.md: Verified on row differs from README.md\nwant: %s", name, row)
		}
	}
}
