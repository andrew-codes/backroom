# 0041 - TOON output for agents, JSON for programs

Status: accepted (captain intent). Refines 0004.

## Decision

- `--output` takes `text`, `toon` or `json`. The default stays `text`.
- `toon` is for agents: [TOON](https://toonformat.dev/) is a compact encoding of the JSON data model that costs fewer tokens when an agent reads it. `json` is for programs and keeps its shape exactly; nothing about it changed.
- Every command that prints structured output prints it in both formats, including the error body on stderr and the `exec` and `run` result with `exit_code`. `toon` is the same document as `json`: same keys, same values, same order.
- Encoding uses the official `github.com/toon-format/toon-go` (spec v4.4, with its decoder). `writeTOON` in `internal/cli/toon.go` marshals the value to JSON first and re-reads it with key order kept, so `json` tags, `omitempty` and custom marshallers decide the shape for both formats, and no command needs format-specific code. Commands call `writeOut(d.Out, opts.output, v)` when `opts.structured()`.
- `-t` is refused with `toon` as it is with `json`.
- Docs, installable skills and help text tell agents to use `--output toon`, and describe `json` as the programmatic format.

## Not decided here

- No agent detection and no `toon` default. The repo has no agent signal today, and adding one would make the same command print different output depending on the environment. An agent passes `--output toon` or `-o toon`.

## Tests

`internal/cli/toon_test.go` holds golden output (tabular arrays, nested objects, quoting, list form), and a parity test that decodes each command's `toon` output with the reference decoder and compares it with the `json` output of the same command.
