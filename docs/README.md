# Docs layout

This directory holds the human documentation for backroom, written as plain portable Markdown so a static site generator can publish it to GitHub Pages later. No site is built or deployed yet, and no generator is chosen.

- Every page starts with front matter containing `title` and `order`. `order` sorts pages within their section.
- Each section is a directory with an `index.md`. The top-level `index.md` is the home page.
- Links are relative and point at `.md` files. Use `../` to climb, never absolute paths or site URLs.
- Pages in this directory with no front matter, such as this note, are not part of the site.
- Agent-only material lives in `../agent-docs/` and must not be linked from here.
