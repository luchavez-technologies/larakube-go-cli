# Working on larakube-go-cli

Rules for people and AI tools. This is a Go program for people who know Go and `kubectl`. It is not a translation of the PHP CLI.

## Before you write a command

1. [Decision 0001](docs/decisions/0001-move-the-cli-to-go-one-command-at-a-time.md) says whether it belongs here at all.
2. Read the PHP command for **what it does**: what it reads, its edge cases, its tests. Leave its names, flags and structure behind.
3. When it ships here, the PHP one is removed in the same release. Never two ways to do one thing.

## Rules

[Decision 0002](docs/decisions/0002-go-conventions-not-laravel-ones.md) has them in full, with reasons.

- `larakube <noun> <verb>`. Never a colon.
- Data to stdout, questions and messages to stderr. `--output json` on every command that prints data.
- Nothing is asked without a terminal. Say which argument or flag is missing instead.
- Flags and output in `internal/cli`, the work in its own package under `internal/`.
- Take `context.Context` first and honour it. Return errors, wrapped with `%w`, in lowercase and without a full stop.
- No globals, no `init()`, no interface with one implementation, no helper package called `utils`.
- `client-go`, never `kubectl` as a subprocess.
- Write for someone who does not run servers for a living: "Image not found", not "ImagePullBackOff".
- A comment says why. What the code does, the code says. No dates or history.
- Never print or log a Secret's value. Examples use `example.com`.

## Tests

A change without a test that fails without it is not finished. No test needs the internet or a cluster.

| To test | Use |
|---|---|
| A command as people run it: output, messages, exit code | A story in `cmd/larakube/testdata/script`. It runs the program against a made-up server, described in the same file |
| What a package works out | A table-driven test with client-go's fake clientset |
| A web API | `httptest.NewServer` |
| A question | Pass in an `askFunc` that answers it |
| Time | Pass in the time, or `testing/synctest` |
| Files | `t.TempDir()` |

- Each command has a story for a script, one for JSON, and one for a server that refuses it.
- The standard `testing` package says what went wrong: got, then want. No assertion library.
- Call `t.Parallel()`. The race detector is on in `make test`.
- Code that reads what people type or paste gets a fuzz test.

## Before you commit

```sh
make check   # tests with the race detector, the linter, known vulnerabilities, a tidy go.mod
```

- [Conventional Commits](https://www.conventionalcommits.org). Releases and their notes come from them.
- Dependencies: the latest release, and only when the standard library can't do it well. Say why in the commit.
- A choice that later work must follow becomes a new file in `docs/decisions`.
