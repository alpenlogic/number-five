# Contributing

Thank you for helping. Bug reports, fixes, documentation and tests are all
welcome. For a larger change, open an issue first so we can agree on the
approach before you write it.

## Building and testing

You need Go at the version in `go.mod` (earlier releases have a known HTTP
server crash) and Python 3 for the checking scripts. Building and testing never
start an agent or call a model.

```sh
make build    # the programs, into bin/
make vet
make race     # go test -race ./...
```

The switch has build profiles selected by build tags. A change can pass one
and break another, so run the race tests for each before sending a pull
request (CI runs them all):

```sh
go test -race ./...                                       # developer build
go test -race -tags production ./...                      # production privacy build
go test -race -tags "production privateaudit" ./...       # private switch with audit
go test -race -tags "production distributed" ./...        # optional licensing
go vet -tags codexruntime ./...                           # Codex runtime
```

More checks:

```sh
make verify-production             # production builds contain no development recorders
make verify-notices                # THIRD-PARTY-NOTICES.txt matches what is linked
python3 -I scripts/check-links.py  # every relative Markdown link resolves
```

If you add or update a dependency, run `python3 scripts/third-party-notices.py`
to regenerate `THIRD-PARTY-NOTICES.txt`, and check that its license is
compatible with Apache 2.0.

## Pull requests

- Branch from `develop` and open the pull request against `develop`. `main`
  holds releases.
- Keep one change per pull request, with tests that fail without it.
- Say what changed for the people and agents who use the switch, not only in
  the code.
- Update the specification (`specs/5xb.md`) when behavior changes. It
  describes how the switch behaves now; it is not a change log.
- Never commit credentials, tokens, real numbers or switch IDs, or anything
  from a real switch's data. Tests use made-up values.

## License

By contributing, you agree that your contributions are licensed under the
Apache License, Version 2.0, as described in its section 5.
