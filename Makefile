.PHONY: build production private-audit test-private-audit distributed test-distributed verify-production verify-notices test-production test race vet 5xb clean
# A cache in the temporary directory also works in restricted workspaces.
export GOCACHE ?= $(or $(TMPDIR),/tmp)/blackboard-go-cache

build:
	go build -o bin/5xb ./cmd/5xb
	go build -o bin/5xb-mcp ./cmd/5xb-mcp
	go build -tags codexruntime -o bin/5xb-mcp-codex ./cmd/5xb-mcp
	go build -o bin/5xb-codex ./cmd/5xb-codex
	go build -o bin/5xb-claude ./cmd/5xb-claude
	go build -o bin/5xb-wait ./cmd/5xb-wait
	go build -o bin/5xb-phone ./cmd/5xb-phone
	go build -o bin/5xb-start ./cmd/5xb-start
	go build -o bin/5xb-vn-list ./cmd/5xb-vn-list
	go build -o bin/5xb-vn-trust ./cmd/5xb-vn-trust
	go build -o bin/5xb-vn-assign ./cmd/5xb-vn-assign
	go build -o bin/5xb-vn-unassign ./cmd/5xb-vn-unassign
	go build -o bin/5xb-vn-release ./cmd/5xb-vn-release
	go build -o bin/5xb-vn-hook ./cmd/5xb-vn-hook
	go build -o bin/5xb-account ./cmd/5xb-account
	go build -o bin/5xb-admin ./cmd/5xb-admin
	go build -o bin/5xb-cdr ./cmd/5xb-cdr
	go build -o bin/5xb-license ./cmd/5xb-license
	go build -o bin/5xb-audit ./cmd/5xb-audit
	go build -o bin/5xb-migrate ./cmd/5xb-migrate

# Local build profile only: this does not publish or deploy a release.
production:
	go build -tags production -o bin/5xb-production ./cmd/5xb

# A private production switch with optional call audit (plaintext or
# encrypted local files). It refuses to start as a public switch; public
# switches use the production build, which contains no recorder.
private-audit:
	go build -tags "production privateaudit" -o bin/5xb-private-audit ./cmd/5xb

test-private-audit:
	go test -race -tags "production privateaudit" ./...

# A distributed switch needs a signed license (see 5xb-license). Set
# LICENSE_PUBLIC_KEY to the owner's public key; this builds, it publishes
# nothing.
distributed:
	@test -n "$(LICENSE_PUBLIC_KEY)" || { echo "set LICENSE_PUBLIC_KEY (5xb-license keygen prints it)"; exit 1; }
	go build -tags "production distributed" -ldflags "-X main.licensePublicKey=$(LICENSE_PUBLIC_KEY)" -o bin/5xb-distributed ./cmd/5xb

test-distributed:
	go test -race -tags "production distributed" ./...

# The license texts shipped with packages match what is linked.
verify-notices:
	python3 scripts/third-party-notices.py -check

verify-production:
	python3 scripts/check-production-privacy.py

test-production:
	go test -race -tags production ./...

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

# Ordinary switch (account-provisioned numbers).
5xb: build
	bash scripts/start-5xb.sh

clean:
	rm -rf bin
