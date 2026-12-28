# Contributing

Thank you for helping. Open an issue before a large change, so that we can agree on it first.

## Run the checks

| Command | What it does | Needs |
| --- | --- | --- |
| `gofmt -l .`, `go vet .` and `go test .` in `sensor/` | The format check and the unit tests | Go 1.27 |
| `make demo` | A real box, compared with Tetragon and the test server. Does not run the sensor | Docker on ARM64, Python 3, `gh` |
| `make demo-k8s` | The same through Tetragon and the sensor in a kind cluster | Also `kind`, `kubectl`, `helm` |

The first row runs on each pull request and each push to main. Run `make demo-k8s` yourself when you change how the sensor reads events.
[Test results](docs/findings.md) says what the last two do on your machine.

## Pull requests

- Keep each pull request to one change.
- Say what changes and why, and how you tested it.
- Add or update a test when behavior changes, and update the docs that describe it.
