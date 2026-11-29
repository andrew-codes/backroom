package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var mdLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// repoRoot is the repository root, two levels above this package.
var repoRoot = filepath.Join("..", "..")

func linkTargets(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range mdLink.FindAllStringSubmatch(string(b), -1) {
		u := m[1]
		if strings.Contains(u, "://") || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "mailto:") {
			continue
		}
		out = append(out, strings.SplitN(u, "#", 2)[0])
	}
	return out
}

func TestInstallableSkillLinksResolve(t *testing.T) {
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
	for _, f := range files {
		for _, target := range linkTargets(t, f) {
			if _, err := os.Stat(filepath.Join(filepath.Dir(f), target)); err != nil {
				t.Errorf("%s links to %q, which does not resolve", f, target)
			}
		}
	}
}

func TestInstallableSkillsAreComplete(t *testing.T) {
	for _, name := range []string{"test-desktop-app", "parallel-guests", "teardown", "author-config"} {
		dir := filepath.Join(repoRoot, "installable_skills", name)
		if _, err := os.Stat(filepath.Join(dir, "README.md")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		s := string(b)
		if !strings.HasPrefix(s, "---\nname: backroom-"+name+"\ndescription: ") {
			t.Errorf("%s/SKILL.md: front matter needs name backroom-%s and a description", name, name)
		}
		if strings.Contains(s, "—") {
			t.Errorf("%s/SKILL.md: contains an em dash", name)
		}
	}
}
