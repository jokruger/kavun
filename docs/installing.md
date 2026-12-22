# Installing

## Install the CLI with Go tooling

Requires Go 1.26 or later.

```sh
go install github.com/jokruger/kavun/cmd/kavun@latest
```

Make sure `$GOPATH/bin` (or `$HOME/go/bin`) is on your `PATH`.

## Using the CLI

Run a `.kvn` script by naming it:

```sh
kavun hello.kvn
```

Everything after the file is the script's arguments (`os.args()`). The other commands take their options before
their operands:

```sh
kavun run -O2 app.kvn x y            # run with options
kavun run -e '"abc".pad_start(5)'    # run code, print its last expression's value
kavun check app.kvn                  # parse and compile without running
kavun test rules_test.kvn            # check the file's // => and // Error: lines
kavun build app.kvn                  # compile into app.kvc; kavun run app.kvc runs it
kavun doc string.pad_start           # the reference, built into the binary
```

An error is printed with a `hint:` line — what to write instead — before its trace:

```text
Runtime Error: invalid_method: type string has no method uper
	hint: did you mean upper?
	at hello.kvn:4:15 in hello
```

[cli.md](cli.md) is the whole command: every subcommand and flag, exit codes, compiled files and signing keys,
colour, and the JSON diagnostics of `--json`.

### Hashbang / shebang scripts

Add a hashbang line as the first line of your script to make it directly executable:

```go
#!/usr/bin/env kavun

io := import("io")
io.print("Hello Kavun!")
```

Then make the file executable and run it:

```sh
chmod +x hello.kvn
./hello.kvn
```

A script without the `.kvn` extension runs through `kavun run`: `#!/usr/bin/env -S kavun run`.

## Building from source

The project uses [just](https://github.com/casey/just) as its build tool. Install it before proceeding
(`brew install just` on macOS, or see the just documentation for other platforms).

Clone the repository and enter the project directory:

```sh
git clone https://github.com/jokruger/kavun.git
cd kavun
```

### Common recipes

| Command        | Description                                                          |
| -------------- | -------------------------------------------------------------------- |
| `just build`   | Generate sources and compile the `kavun` binary into `./build/kavun` |
| `just install` | Build and copy the binary to `$HOME/bin/`                            |
| `just test`    | Run the full test suite                                              |
| `just clean`   | Remove build artefacts and profiling files                           |

Run `just` with no arguments to list all available recipes.
