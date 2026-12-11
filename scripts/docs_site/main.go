// Command docs_site renders docs/**/*.md into a dependency-free static site.
//
//	go run ./scripts/docs_site -src docs -out dist-docs
//
// It intentionally supports the small Markdown subset the docs use: headings,
// paragraphs, unordered/ordered lists, fenced code blocks, tables, blockquotes,
// inline code/bold/links, and horizontal rules. Links ending in .md are
// rewritten to .html so the output works from any static host.
package main

import (
	"flag"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type page struct {
	Rel    string // e.g. "providers.html"
	Title  string
	Group  string // "guide" | "cookbook"
	HTML   string
	Source string
}

func main() {
	src := flag.String("src", "docs", "docs directory")
	out := flag.String("out", "dist-docs", "output directory")
	flag.Parse()

	pages, err := renderAll(*src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docs_site:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Join(*out, "cookbook"), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "docs_site:", err)
		os.Exit(1)
	}
	for _, p := range pages {
		dest := filepath.Join(*out, p.Rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "docs_site:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(dest, []byte(layout(p, pages)), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "docs_site:", err)
			os.Exit(1)
		}
	}
	if err := os.WriteFile(filepath.Join(*out, "style.css"), []byte(siteCSS), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "docs_site:", err)
		os.Exit(1)
	}
	fmt.Printf("docs_site: wrote %d pages to %s\n", len(pages), *out)
}

func renderAll(src string) ([]page, error) {
	var pages []page
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		rel, _ := filepath.Rel(src, path)
		rel = filepath.ToSlash(rel)
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		md := string(source)
		if strings.HasPrefix(md, "---\n") {
			if i := strings.Index(md[4:], "\n---\n"); i >= 0 {
				md = md[4+i+5:]
			}
		}
		title := firstHeading(md)
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(rel), ".md")
		}
		group := "guide"
		if strings.HasPrefix(rel, "cookbook/") {
			group = "cookbook"
		}
		if rel == "README.md" {
			// The site landing page is docs/index.md.
			return nil
		}
		if strings.HasSuffix(rel, "/README.md") {
			rel = strings.TrimSuffix(rel, "README.md") + "index.md"
		}
		pages = append(pages, page{
			Rel:    strings.TrimSuffix(rel, ".md") + ".html",
			Title:  title,
			Group:  group,
			HTML:   renderMarkdown(md),
			Source: strings.TrimSuffix(rel, ".md"),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(pages, func(i, j int) bool {
		if pages[i].Rel == "index.html" {
			return true
		}
		if pages[j].Rel == "index.html" {
			return false
		}
		if pages[i].Group != pages[j].Group {
			return pages[i].Group < pages[j].Group
		}
		return pages[i].Rel < pages[j].Rel
	})
	return pages, nil
}

var headingRe = regexp.MustCompile(`^#\s+(.*)$`)

func firstHeading(md string) string {
	for _, line := range strings.Split(md, "\n") {
		if m := headingRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func layout(cur page, pages []page) string {
	base := strings.Repeat("../", strings.Count(cur.Rel, "/"))
	var nav strings.Builder
	nav.WriteString(`<a class="brand" href="` + base + `index.html">Forge 文档</a>`)
	nav.WriteString(`<nav>`)
	section := ""
	for _, p := range pages {
		if p.Rel == "index.html" {
			continue
		}
		label := "指南"
		if p.Group == "cookbook" {
			label = "Cookbook"
		}
		if label != section {
			if section != "" {
				nav.WriteString(`</div>`)
			}
			nav.WriteString(`<div class="nav-group"><div class="nav-label">` + label + `</div>`)
			section = label
		}
		cls := ""
		if p.Rel == cur.Rel {
			cls = ` class="active"`
		}
		nav.WriteString(`<a` + cls + ` href="` + base + p.Rel + `">` + html.EscapeString(p.Title) + `</a>`)
	}
	if section != "" {
		nav.WriteString(`</div>`)
	}
	nav.WriteString(`</nav>`)

	return `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>` + html.EscapeString(cur.Title) + ` · Forge</title>
<link rel="stylesheet" href="` + base + `style.css">
</head><body>
<div class="shell">
<aside>` + nav.String() + `</aside>
<main>
<article>
` + cur.HTML + `
</article>
<footer>Forge 文档 · 由 scripts/docs_site 从 docs/ 生成 · 单二进制、零外部运行时</footer>
</main>
</div>
</body></html>
`
}

var (
	codeFence  = regexp.MustCompile("^```")
	orderedRe  = regexp.MustCompile(`^\s*\d+\.\s+`)
	linkRe     = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	boldRe     = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	inlineCode = regexp.MustCompile("`([^`]+)`")
	tableSep   = regexp.MustCompile(`^\s*\|?[\s:|-]+\|[\s:|-]*$`)
)

func renderMarkdown(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var b strings.Builder
	var para []string
	var list []string
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		b.WriteString("<p>" + inline(strings.Join(para, " ")) + "</p>\n")
		para = nil
	}
	flushList := func() {
		if len(list) == 0 {
			return
		}
		b.WriteString("<ul>\n")
		for _, item := range list {
			b.WriteString("<li>" + inline(item) + "</li>\n")
		}
		b.WriteString("</ul>\n")
		list = nil
	}
	inCode := false
	var code []string
	codeLang := ""
	inTable := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if codeFence.MatchString(trimmed) {
			if inCode {
				b.WriteString(`<pre><code class="lang-` + html.EscapeString(codeLang) + `">` + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>\n")
				code = nil
				inCode = false
			} else {
				flushPara()
				flushList()
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			}
			continue
		}
		if inCode {
			code = append(code, line)
			continue
		}

		// Tables: header row followed by a separator row.
		if !inTable && strings.Contains(line, "|") && i+1 < len(lines) && tableSep.MatchString(lines[i+1]) {
			flushPara()
			flushList()
			inTable = true
			header := splitRow(line)
			b.WriteString("<div class=\"table-wrap\"><table><thead><tr>")
			for _, h := range header {
				b.WriteString("<th>" + inline(h) + "</th>")
			}
			b.WriteString("</tr></thead><tbody>\n")
			i++ // skip separator
			continue
		}
		if inTable {
			if strings.Contains(line, "|") && trimmed != "" {
				b.WriteString("<tr>")
				for _, c := range splitRow(line) {
					b.WriteString("<td>" + inline(c) + "</td>")
				}
				b.WriteString("</tr>\n")
				continue
			}
			b.WriteString("</tbody></table></div>\n")
			inTable = false
		}

		switch {
		case trimmed == "":
			flushPara()
			flushList()
		case strings.HasPrefix(trimmed, "#"):
			flushPara()
			flushList()
			level := 0
			for level < len(trimmed) && trimmed[level] == '#' {
				level++
			}
			text := strings.TrimSpace(trimmed[level:])
			if level > 6 {
				level = 6
			}
			id := slug(text)
			fmt.Fprintf(&b, "<h%d id=\"%s\">%s</h%d>\n", level, id, inline(text), level)
		case strings.HasPrefix(trimmed, ">"):
			flushPara()
			flushList()
			b.WriteString("<blockquote>" + inline(strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))) + "</blockquote>\n")
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			flushPara()
			list = append(list, strings.TrimSpace(trimmed[2:]))
		case orderedRe.MatchString(line):
			flushPara()
			list = append(list, orderedRe.ReplaceAllString(strings.TrimSpace(line), ""))
		case trimmed == "---" || trimmed == "***":
			flushPara()
			flushList()
			b.WriteString("<hr>\n")
		default:
			flushList()
			para = append(para, trimmed)
		}
	}
	if inCode {
		b.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>\n")
	}
	if inTable {
		b.WriteString("</tbody></table></div>\n")
	}
	flushPara()
	flushList()
	return b.String()
}

func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

var (
	slugNonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	slugSpace   = regexp.MustCompile(`\s+`)
)

func slug(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	s = slugNonWord.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	return s
}

func inline(s string) string {
	s = html.EscapeString(s)
	s = inlineCode.ReplaceAllString(s, `<code>$1</code>`)
	s = boldRe.ReplaceAllString(s, `<strong>$1</strong>`)
	s = linkRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := linkRe.FindStringSubmatch(m)
		href := sub[2]
		if strings.HasSuffix(href, ".md") {
			href = strings.TrimSuffix(href, ".md") + ".html"
			href = strings.Replace(href, "README.html", "index.html", 1)
		}
		return `<a href="` + href + `">` + sub[1] + `</a>`
	})
	return s
}

const siteCSS = `:root{--bg:#f6f7f9;--panel:#fff;--ink:#18202b;--muted:#5c6675;--line:#dce1e8;--accent:#0f766e;--code:#eef1f5}
@media(prefers-color-scheme:dark){:root{--bg:#0f1216;--panel:#161b22;--ink:#e6ebf2;--muted:#9aa5b4;--line:#28313c;--accent:#5eead4;--code:#1b222b}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--ink);font:16px/1.7 Inter,"Noto Sans SC",system-ui,-apple-system,"Segoe UI",sans-serif}
.shell{display:grid;grid-template-columns:260px minmax(0,1fr);min-height:100vh}
aside{position:sticky;top:0;height:100vh;overflow:auto;padding:22px 16px;border-right:1px solid var(--line);background:var(--panel)}
.brand{display:block;font-weight:800;letter-spacing:-.02em;font-size:1.05rem;color:var(--ink);text-decoration:none;margin-bottom:18px}
nav a{display:block;padding:6px 10px;border-radius:8px;color:var(--muted);text-decoration:none;font-size:14px}
nav a:hover{background:var(--code);color:var(--ink)}
nav a.active{background:color-mix(in srgb,var(--accent) 14%,transparent);color:var(--accent);font-weight:700}
.nav-group{margin-bottom:14px}
.nav-label{font-size:11px;letter-spacing:.14em;text-transform:uppercase;color:var(--muted);margin:6px 10px}
main{padding:34px clamp(18px,5vw,64px) 60px;max-width:900px}
article h1{font-size:2rem;letter-spacing:-.02em;line-height:1.2;margin:0 0 1rem}
article h2{margin-top:2.2rem;font-size:1.35rem;border-bottom:1px solid var(--line);padding-bottom:.35rem}
article h3{margin-top:1.6rem;font-size:1.1rem}
p{margin:.75rem 0;color:var(--ink)}
code{background:var(--code);padding:1px 5px;border-radius:5px;font:.88em ui-monospace,SFMono-Regular,Consolas,monospace}
pre{background:var(--panel);border:1px solid var(--line);border-radius:10px;padding:14px 16px;overflow:auto}
pre code{background:none;padding:0;font-size:13px;line-height:1.65}
.table-wrap{overflow:auto}
table{width:100%;border-collapse:collapse;margin:1rem 0;font-size:14px}
th,td{border:1px solid var(--line);padding:8px 10px;text-align:left;vertical-align:top}
th{background:var(--code)}
blockquote{margin:1rem 0;padding:.6rem 1rem;border-left:3px solid var(--accent);background:var(--panel);color:var(--muted)}
a{color:var(--accent)}
hr{border:none;border-top:1px solid var(--line);margin:2rem 0}
footer{margin-top:3rem;padding-top:1rem;border-top:1px solid var(--line);color:var(--muted);font-size:12px}
@media(max-width:820px){.shell{grid-template-columns:1fr}aside{position:static;height:auto;border-right:none;border-bottom:1px solid var(--line)}}
`
