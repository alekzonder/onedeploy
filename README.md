# onedeploy

onedeploy is a release and deploy service of the one* family (onecheck,
onenotify, onebuilder). It rolls out the artifacts built by onebuilder to
servers, by product and environment, carefully and without downtime. It keeps
a detailed journal, remembers what is deployed where, can roll back and pin
versions. It depends neither on an infrastructure repository nor on Ansible.

The product describes itself in a `.onedeploy.yaml` file in its repository.
The deployment itself is done by modules, separate executables that know one
kind of target.

## Status

Under construction. Stage 1 contains:

- the formats: the product file, the release document and the state document;
- the module protocol and the public SDK for module authors (`pkg/module`);
- the `docker` module (`onedeploy-docker`).

## Development

    make check   # gofmt, go vet, golangci-lint, tests with the race detector
    make build   # binaries into dist/

See AGENTS.md for the rules of the repository.
