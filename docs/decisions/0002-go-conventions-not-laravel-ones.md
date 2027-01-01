# 0002: Go conventions, not Laravel ones

**Status:** Accepted

## Context

The commands that move here come from a Laravel Zero app. Copied as they are, they would bring Laravel's habits along: `app:status` names, a class per command, traits, a service container. People who know Go or `kubectl` would find a foreign program.

## Decision

What a command does moves. How it was written and named does not.

### Commands

| Laravel habit | Here |
|---|---|
| `app:status` | `larakube app status`: a noun, then a verb. No colon, not even as an alias |
| `{environment}` decides the server | `--context` and the current context, as in `kubectl` |
| `--json` | `--output json`, short `-o json` |
| `--no-interaction` | Nothing to set. Without a terminal, nothing is asked |
| `--force` to skip a question | `--yes` |
| Output and messages mixed | Data on stdout, questions and messages on stderr |

- The same verb means the same thing everywhere: `list`, `status`, `logs`, `restart`, `pause`, `resume`, `remove`.
- An argument is the thing acted on. Everything else is a flag with a long name.
- A command that deletes or stops something asks first. Without a terminal it needs `--yes`.
- JSON keys are a promise to scripts. Adding one is fine, renaming or removing one is a breaking change.

### Code

| Laravel habit | Here |
|---|---|
| Traits and base classes | Plain functions and small packages |
| Service container, facades | Pass what is needed as an argument. No globals, no `init()` |
| Exceptions | Return errors, wrapped with `%w` and the thing being done |
| A folder per kind of class | A package per subject: `registry`, `health`, `kube` |
| Interfaces up front | An interface only where a second implementation exists, declared by its user |
| Running `kubectl` | `client-go` |

`internal/cli` reads flags and writes output. What a command works out lives in a package that knows nothing of flags or tables.

[Effective Go](https://go.dev/doc/effective_go), the [Go code review comments](https://go.dev/wiki/CodeReviewComments) and the [Command Line Interface Guidelines](https://clig.dev) settle what this page does not.

## Consequences

- Tests walk every command and fail on a colon, a missing description or example, or a data command without `--output`.
- Whoever used `app:status` has to learn `app status`. The release that removes the old command says so.
- This replaces the hidden aliases in [0001](0001-move-the-cli-to-go-one-command-at-a-time.md).
