# larakube-go-cli

The LaraKube CLI, moving to Go one command at a time.

It is at an early stage. Use the [released LaraKube CLI](https://github.com/luchavez-technologies/larakube-cli) for everyday work.

## Commands

```console
$ larakube app list
╭───────┬─────────────────┬─────────┬────────────────╮
│ App   │ Address         │ Version │ Namespace      │
├───────┼─────────────────┼─────────┼────────────────┤
│ gitea │ git.example.com │ 1.2.3   │ larakube-gitea │
│ n8n   │ n8n.example.com │ 2.1.0   │ larakube-n8n   │
╰───────┴─────────────────┴─────────┴────────────────╯
```

```console
$ larakube app status git.example.com
╭────────┬─────────┬───────┬──────────┬───────────────┬────────────────────────────────╮
│ Part   │ Status  │ Ready │ Restarts │ Memory        │ Last stop                      │
├────────┼─────────┼───────┼──────────┼───────────────┼────────────────────────────────┤
│ web    │ Running │ 1/1   │ 0        │ 121 of 352 MB │ -                              │
│ worker │ Running │ 1/1   │ 2        │ 96 of 256 MB  │ OOMKilled, exit 137, 3h12m ago │
╰────────┴─────────┴───────┴──────────┴───────────────┴────────────────────────────────╯
```

With several servers in your kubeconfig, it asks which one to use. `app status` without an address asks which app. A script is never asked: it gets the server in use now, and plain columns instead of a table.

`--context` and `--kubeconfig` work as they do in `kubectl`. `--output json` prints data for scripts.

## Development

Needs the Go version in [`go.mod`](go.mod).

```sh
make build   # bin/larakube
make test
make lint
```

| Folder | Holds |
|---|---|
| `cmd/larakube` | The program's entry point |
| `internal/cli` | Commands: flags, arguments and output |
| `internal/health` | How the parts of an app are doing |
| `internal/kube` | The connection to a server |
| `internal/registry` | The list of installed apps |

[`AGENTS.md`](AGENTS.md) has the rules for changing it, for people and AI tools alike. The reasons are in [`docs/decisions`](docs/decisions).

## License

[Functional Source License 1.1, MIT Future License](LICENSE), the same as the LaraKube CLI.
