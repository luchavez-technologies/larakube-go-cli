# larakube-go-cli

The LaraKube CLI, moving to Go one command at a time.

It is at an early stage. Use the [released LaraKube CLI](https://github.com/luchavez-technologies/larakube-cli) for everyday work.

## Install

Download the file for your computer from [Releases](https://github.com/luchavez-technologies/larakube-go-cli/releases), check it against `checksums.txt`, and unpack it. With Go installed:

```sh
go install github.com/luchavez-technologies/larakube-go-cli/cmd/larakube@latest
```

Both programs are called `larakube`, so keep this one outside your `PATH` if you also use the released LaraKube CLI.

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

```console
$ larakube app limits git.example.com
╭────────────┬───────────────┬────────────────────┬─────────╮
│ Part       │ Memory        │ Processor          │ Set by  │
├────────────┼───────────────┼────────────────────┼─────────┤
│ web/gitea  │ 121 of 352 MB │ 0.01 of 0.5 cores  │ The app │
│ worker/app │ 96 of 256 MB  │ 0.002 of 0.5 cores │ You     │
╰────────────┴───────────────┴────────────────────┴─────────╯
```

`larakube app logs git.example.com` prints the newest lines of the app. `--part worker` picks another part, and `--previous` reads the run before the last restart. Values on lines that name a password, token or key are hidden.

`larakube app settings git.example.com` lists the settings someone added to an app. `--show-values` also shows their values, except those kept as secrets.

`larakube app set git.example.com < changes.json` changes them and restarts the app. The file says what to set, what to keep as a secret and what to remove: `{"set": {"MAIL_FROM": "hello@example.com"}, "secret": {"MAIL_PASSWORD": "..."}, "unset": ["OLD_NAME"]}`. Secrets of your own apps also go to the server's OpenBao, when it has one.

`larakube app restart git.example.com` gives each part new copies, one part at a time, and waits until they are ready. `larakube app pause` stops the app and its scheduled jobs to free memory, and `larakube app resume` brings them back as they were. None of them touches the app's data.

`larakube app run git.example.com -- <command>` runs a command inside the app and prints what it says. The command belongs to the app's own container, so it goes on when you close the program or lose your connection. `--detach` starts it and returns at once. `larakube app output git.example.com --run <id>` reads it again, for about two hours or until the app restarts, and `larakube app cancel git.example.com --run <id>` stops it.

`larakube project deploy production`, in the folder of a Laravel Go or Laravel Rust project, builds its image on your computer, sends it to the project's server over SSH and starts it. It needs Docker or Podman, and about 1 GB of free memory for the build. The old version keeps running until the new one works. If the new one doesn't, you see what it said last. Not in a release yet.

With several servers in your kubeconfig, it asks which one to use. A command about one app, without an address, asks which app. A script is never asked: it gets the server in use now, and plain columns instead of a table.

`--context` and `--kubeconfig` work as they do in `kubectl`. `--namespace` keeps a command to the apps in one namespace. `--output json` prints data for scripts.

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
| `internal/appspec` | Reading an app's package. Not used by a command yet |
| `internal/cli` | Commands: flags, arguments and output |
| `internal/apply` | Gives a server an app's objects, checked first, and removes what an update left behind |
| `internal/awssign` | Signs addresses the way Amazon asks, which shared storage reads too |
| `internal/certificates` | Chooses how the router gets the HTTPS certificate for an app |
| `internal/commons` | A database, a Valkey space and storage for one app, each with its own login, and the choice of which shared service it gets. Not used by a command yet |
| `internal/health` | How the parts of an app are doing |
| `internal/image` | Builds a project's image and puts it on a server |
| `internal/install` | Installs or updates an app with the pieces above and below. Not used by a command yet |
| `internal/kube` | The connection to a server |
| `internal/lifecycle` | Pausing, resuming and restarting an app |
| `internal/limits` | How much an app may use |
| `internal/logins` | Making the passwords and keys an app needs. Not used by a command yet |
| `internal/logs` | What an app printed |
| `internal/parts` | What an app is made of |
| `internal/project` | Puts a person's own project on its server |
| `internal/record` | What is kept about an installed app, and which addresses are taken |
| `internal/redact` | Hides passwords in what an app printed |
| `internal/registry` | The list of installed apps |
| `internal/releases` | Downloads an app's package and checks its signature and files. Not used by a command yet |
| `internal/space` | Checks that an app fits in a renter's plan. Not used by a command yet |
| `internal/render` | Turning a package into Kubernetes objects. Not used by a command yet |
| `internal/rollout` | Waits until what a server was asked to run is what it runs |
| `internal/runs` | Running a command inside an app |
| `internal/settings` | The settings someone added to an app |
| `internal/vault` | The server's own OpenBao |

[`AGENTS.md`](AGENTS.md) has the rules for changing it, for people and AI tools alike. The reasons are in [`docs/decisions`](docs/decisions).

## License

[Functional Source License 1.1, MIT Future License](LICENSE), the same as the LaraKube CLI.
