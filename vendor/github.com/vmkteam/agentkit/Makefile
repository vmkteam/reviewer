LINT_VERSION := v2.15.0

PKG := `go list -f {{.Dir}} ./...`

# test-live: H picks one harness (claude, codex, opencode), empty runs them all
# and the docker tests. Live tests run the installed harnesses end to end: they
# live in the e2e package as TestLive<Harness>…, built only with -tags live.
# RECORD=1 writes the harness outputs into the testdata of the installed version.
# H=claude, H=codex and H=opencode are the one-shot runs, H=claude-session,
# H=codex-session and H=opencode-session the live sessions: their records may
# be of different releases. H=claude-interactive is the turn of Claude
# Code in its TUI in tmux.
LIVE_claude := Claude$$
LIVE_claude-session := ClaudeSession
LIVE_claude-interactive := ClaudeInteractive
LIVE_codex := Codex$$
LIVE_codex-session := CodexSession
LIVE_opencode := Opencode$$
LIVE_opencode-session := OpencodeSession

# schema: the packages that check their protocol types against a schema, by
# their TestSchema with the -update flag.
SCHEMA_PKG := $(addprefix ./,$(patsubst %/,%,$(dir $(wildcard */schema_test.go))))

# names: NAMES is a list of private names, a file out of the repository; the
# target fails when one is in the tree, the history, a message, a file name, a
# branch or a tag. Run it before each push of records and each tag.
.PHONY: tools fmt lint test test-race test-live schema prices names mod

tools:
	@curl -sfL https://raw.githubusercontent.com/golangci/golangci-lint/${LINT_VERSION}/install.sh | sh -s -- -b $$(go env GOPATH)/bin ${LINT_VERSION}

fmt:
	@golangci-lint fmt

lint:
	@golangci-lint version
	@golangci-lint config verify
	@golangci-lint run

test:
	@echo "Running tests"
	@go test -count=1 $(GOFLAGS) -coverprofile=coverage.txt -covermode count $(PKG)

test-race:
	@CGO_ENABLED=1 go test -count=1 -race $(PKG)

test-live:
	@if [ -n "$(H)" ] && [ -z "$(LIVE_$(H))" ]; then echo "test-live: H is claude, claude-session, claude-interactive, codex, codex-session, opencode or opencode-session"; exit 2; fi; \
	AGENTKIT_RECORD=$(RECORD) go test -count=1 -tags live -run '^TestLive$(LIVE_$(H))' -timeout 30m -v ./e2e

schema:
	@if [ -z "$(SCHEMA_PKG)" ]; then echo "schema: no package with TestSchema"; exit 0; fi; \
	go test -count=1 -run TestSchema $(SCHEMA_PKG) -args -update

prices:
	@go generate ./...

names:
	@./scripts/names.sh "$(NAMES)"

mod:
	@go mod tidy
