# 0001: Move the CLI to Go, one command at a time

**Status:** Accepted

## Context

The LaraKube CLI is about 161,000 lines of PHP with 396 command files. Even a small command starts PHP and runs `kubectl`. Listing the installed apps on a local cluster took 0.65 s and 121 MB there, and 0.02 s and 27 MB here (one run of each).

Rewriting all of it at once would stop other work for a long time and lose behaviour that its tests protect.

## Decision

- A command moves when Go gives people something: it is short, runs often, and mostly talks to the server.
- A command stays in PHP when something else does the heavy work, such as a framework's own installer, or when it holds a lot of proven logic and runs rarely.

| Moves first | Later, if it proves worth it | Stays |
|---|---|---|
| Listing apps, status, logs, restart, pause and resume | Running a command in an app, app settings, backups | Creating projects, creating servers, installing apps |

- **One way only.** When this program is released with a command, the PHP version of that command is removed in the same release. Until then, nothing else may depend on the command here.
- Commands follow Go and Kubernetes habits: `larakube app list`, not `app:list`. A moved command's old name keeps working, as a hidden alias, until a breaking release removes it.
- Data goes to stdout and messages to stderr, so output can be piped.
- Cobra for commands, client-go for Kubernetes, Huh for questions, Lip Gloss for tables, and GoReleaser for builds.
- Questions and borders are for a person at a terminal. Without one, nothing is asked and tables are plain columns.

### The bridge stays its own program

[larakube-bridge](https://github.com/luchavez-technologies/larakube-bridge) runs all the time inside LaraKube Cloud, with short-lived access to many customers' servers. This program runs once, with one person's own access.

- The bridge must stay small enough to review in full. This program will keep growing.
- An update here must not restart someone's open terminal there.
- The bridge needs about 4 MB of memory. It talks to Kubernetes directly and has no need for client-go.

If both come to need the same rules, such as what makes an app healthy, those rules move to a package that both import.

## Consequences

- For a while there are two codebases for one CLI. The table above says where a command belongs.
- People still install one `larakube`. How the two programs ship together is decided before the first release.
