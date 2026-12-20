package docscheck

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/andrew-codes/backroom/internal/cli"
	"github.com/andrew-codes/backroom/internal/config"
)

// projectDocs are the Markdown files a reader or a coding agent follows: the
// README, AGENTS.md, CONTRIBUTING.md and everything under docs/. The installable skills are
// checked in docscheck_test.go; agent-docs/ is not checked by this package.
func projectDocs(t *testing.T) []string {
	t.Helper()
	files := []string{filepath.Join(repoRoot, "README.md"), filepath.Join(repoRoot, "AGENTS.md"), filepath.Join(repoRoot, "CONTRIBUTING.md")}
	err := filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(p string, d os.DirEntry, err error) error {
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

// fence is one fenced code block: its info string, the 1-based line of its
// opening fence and its body.
type fence struct {
	lang string
	line int
	body string
}

func fences(s string) []fence {
	var out []fence
	var cur *fence
	var body strings.Builder
	for i, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "```") {
			if cur != nil {
				body.WriteString(line + "\n")
			}
			continue
		}
		if cur == nil {
			cur = &fence{lang: strings.TrimSpace(strings.TrimPrefix(trimmed, "```")), line: i + 1}
			body.Reset()
			continue
		}
		cur.body = body.String()
		out = append(out, *cur)
		cur = nil
	}
	return out
}

// shellSegments splits one shell line into simple commands, each a list of
// words. It cuts at unquoted separators (| ; & < >) and stops at a comment.
// Quotes and backslashes are removed the way a shell would, so a placeholder
// such as "<hex>" stays one word. In PowerShell a backslash is a path
// separator, not an escape, so it is kept.
func shellSegments(line string, powershell bool) [][]string {
	var segs [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endSegment := func() {
		flush()
		if len(words) > 0 {
			segs = append(segs, words)
		}
		words = nil
	}
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == '\\' && i+1 < len(runes) && !powershell:
			i++
			cur.WriteRune(runes[i])
			inWord = true
		case r == ' ' || r == '\t':
			flush()
		case r == '#' && !inWord:
			endSegment()
			return segs
		case r == '<' && i+1 < len(runes) && unicode.IsLetter(runes[i+1]) && indexRune(runes[i:], '>') > 0:
			// A placeholder such as <digest the script printed> is one word, not a redirect.
			end := i + indexRune(runes[i:], '>')
			cur.WriteString(string(runes[i : end+1]))
			inWord = true
			i = end
		case strings.ContainsRune("|;&<>", r):
			endSegment()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	endSegment()
	return segs
}

// indexRune returns the index of r in runes, or -1.
func indexRune(runes []rune, r rune) int {
	for i, c := range runes {
		if c == r {
			return i
		}
	}
	return -1
}

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// backroomCommands returns each backroom invocation in a shell fence as its
// argument list, without the program name. A line ends in a continuation
// backslash in shell and in a backtick in PowerShell.
func backroomCommands(body string, powershell bool) [][]string {
	continued := func(line string) bool {
		return strings.HasSuffix(line, "\\") || (powershell && strings.HasSuffix(line, "`"))
	}
	var lines []string
	var joined string
	for _, line := range strings.Split(body, "\n") {
		if continued(line) {
			joined += line[:len(line)-1] + " "
			continue
		}
		lines = append(lines, joined+line)
		joined = ""
	}
	var out [][]string
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "$ "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, seg := range shellSegments(line, powershell) {
			for len(seg) > 0 && envAssign.MatchString(seg[0]) {
				seg = seg[1:]
			}
			if len(seg) == 0 {
				continue
			}
			base := filepath.Base(strings.ReplaceAll(seg[0], `\`, "/"))
			if base != "backroom" && base != "backroom.exe" {
				continue
			}
			out = append(out, seg[1:])
		}
	}
	return out
}

var (
	shellLangs      = map[string]bool{"sh": true, "shell": true, "bash": true, "zsh": true, "console": true}
	powershellLangs = map[string]bool{"powershell": true, "pwsh": true, "ps1": true, "ps": true}
)

// TestProjectDocCommandsParse resolves every backroom command in a shell or
// PowerShell fence against the real command tree and parses its flags, so a
// wrong command name or flag fails here. Nothing runs.
func TestProjectDocCommandsParse(t *testing.T) {
	for _, f := range projectDocs(t) {
		for _, block := range fences(read(t, f)) {
			ps := powershellLangs[block.lang]
			if !ps && !shellLangs[block.lang] {
				continue
			}
			for _, args := range backroomCommands(block.body, ps) {
				if err := cli.CheckArgs(args); err != nil {
					t.Errorf("%s:%d: backroom %s does not parse: %v", f, block.line, strings.Join(args, " "), err)
				}
			}
		}
	}
}

// TestDocCommandCheckRejectsWrongCommands runs CheckArgs on command lines the
// docs must never show. A check that accepts one of them passes broken docs.
func TestDocCommandCheckRejectsWrongCommands(t *testing.T) {
	wrong := [][]string{
		// -o is --output, which takes text, toon or json; a file name is not one.
		{"screenshot", "demo", "-o", "shot.png"},
		{"up", "--no-such-flag"},
		// A misspelled subcommand resolves to its group, which cannot take the word.
		{"snapshot", "creat", "web"},
		{"image", "imprt", "bundle.tar.gz"},
	}
	for _, args := range wrong {
		if err := cli.CheckArgs(args); err == nil {
			t.Errorf("backroom %s was accepted; the docs check must reject it", strings.Join(args, " "))
		}
	}
}

// TestDocCommandCheckAcceptsGroupHelp checks that a group's help line, which
// a page may show, is not taken for a misspelled subcommand.
func TestDocCommandCheckAcceptsGroupHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"snapshot", "--help"}, {"image", "--help"}} {
		if err := cli.CheckArgs(args); err != nil {
			t.Errorf("backroom %s was rejected: %v", strings.Join(args, " "), err)
		}
	}
}

// TestBackroomCommandsReadsPowerShell checks the PowerShell reader on the
// shapes the docs use: a backtick continuation, a .\ path to the binary and a
// quoted value with spaces.
func TestBackroomCommandsReadsPowerShell(t *testing.T) {
	body := "$env:BACKROOM_HOME = \"C:\\backroom home\"\n" +
		".\\backroom.exe up `\n" +
		"  --name dev\n" +
		"backroom.exe exec dev -- \"echo hi\"\n"
	got := backroomCommands(body, true)
	want := [][]string{
		{"up", "--name", "dev"},
		{"exec", "dev", "--", "echo hi"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("PowerShell commands = %v, want %v", got, want)
	}
}

var versionOne = regexp.MustCompile(`(?m)^version:\s*1\s*$`)

// TestProjectDocDefinitionsValidate parses and validates every yaml fence that
// holds a version: 1 definition, the way `backroom config validate` does.
func TestProjectDocDefinitionsValidate(t *testing.T) {
	for _, f := range projectDocs(t) {
		for _, block := range fences(read(t, f)) {
			if block.lang != "yaml" && block.lang != "yml" || !versionOne.MatchString(block.body) {
				continue
			}
			cfg, err := config.Parse([]byte(block.body))
			if err == nil {
				err = cfg.Validate()
			}
			if err != nil {
				t.Errorf("%s:%d: version: 1 definition does not validate: %v", f, block.line, err)
			}
		}
	}
}

// slug returns the GitHub anchor for a heading: lower case, letters, digits,
// hyphens and underscores kept, spaces turned into hyphens, the rest dropped.
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

var headingLine = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*\s*$`)

// anchors lists the anchors a Markdown file defines. A repeated heading gets
// the -1, -2 suffixes GitHub gives it.
func anchors(s string) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	inFence := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		m := headingLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		a := slug(m[1])
		if n := seen[a]; n > 0 {
			out[fmt.Sprintf("%s-%d", a, n)] = true
		} else {
			out[a] = true
		}
		seen[a]++
	}
	return out
}

// TestProjectDocLinksResolve checks each relative link in the project docs: the
// file must exist, and a #anchor into a Markdown file must name a heading.
func TestProjectDocLinksResolve(t *testing.T) {
	for _, f := range projectDocs(t) {
		for _, m := range inlineLink.FindAllStringSubmatch(withoutFences(read(t, f)), -1) {
			u := m[1]
			if strings.Contains(u, "://") || strings.HasPrefix(u, "mailto:") {
				continue
			}
			path, frag, _ := strings.Cut(u, "#")
			target := f
			if path != "" {
				target = filepath.Join(filepath.Dir(f), path)
			}
			info, err := os.Stat(target)
			if err != nil {
				t.Errorf("%s links to %q, which does not resolve", f, u)
				continue
			}
			if frag != "" && !info.IsDir() && strings.HasSuffix(target, ".md") && !anchors(read(t, target))[frag] {
				t.Errorf("%s links to %q, which names no heading in %s", f, u, target)
			}
		}
	}
}
