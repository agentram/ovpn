.PHONY: build fmt-check vet test test-cover test-race lint gosec govulncheck docker-validate client-compatibility ansible-lint ansible-syntax repo-hygiene templates-validate actionlint docs-pdf site-serve site-translate site-test ci-local

# Build ./xraykeeper for this workstation with the Linux runtime assets embedded,
# the same way as release binaries.
BUILD_LDFLAGS = -s -w -X xraykeeper/internal/version.pinnedVersion=$$(cat VERSION)
RUNTIME_ASSETS = internal/runtimeassets/assets

build:
	@set -e; for arch in amd64 arm64; do \
		for name in xraykeeper-agent xraykeeper-telegram-bot; do \
			echo "Building $$name for linux/$$arch"; \
			GOOS=linux GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags="$(BUILD_LDFLAGS)" \
				-o "$(RUNTIME_ASSETS)/linux_$$arch/$$name" ./cmd/$$name; \
		done; \
	done
	CGO_ENABLED=0 go build -tags runtimeassets -trimpath -ldflags="$(BUILD_LDFLAGS)" -o xraykeeper ./cmd/xraykeeper

.PHONY: release-files
# The archives of a release for every system, in dist/.
release-files:
	rm -rf dist
	python3 scripts/package_release.py --out dist
	python3 -I scripts/check_artifacts.py dist

fmt-check:
	@files="$$(gofmt -l $$(git ls-files '*.go'))"; \
	if [ -n "$$files" ]; then \
		echo "Not gofmt-formatted:"; \
		echo "$$files"; \
		exit 1; \
	fi

vet:
	go vet ./...

test:
	go test ./...

test-cover:
	go test -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

test-race:
	# Vision uses upstream reflect-based TLS access; retain race instrumentation
	# while disabling checkptr only for the VLESS implementation.
	go test -race -gcflags='github.com/xtls/xray-core/proxy/vless/...=-d=checkptr=0' ./...

lint:
	golangci-lint run --timeout=5m

gosec:
	golangci-lint run --enable-only gosec --timeout=5m

govulncheck:
	govulncheck ./...

# docker-compose.yml and docker-compose.monitoring.yml are kept byte-identical to the embedded
# deploy templates under internal/deploy/templates, so validating them here validates what ships.
docker-validate:
	cp .env.example .env
	docker compose --env-file .env -f docker-compose.yml config -q
	docker compose --env-file .env -f docker-compose.monitoring.yml config -q

client-compatibility:
	XRAYKEEPER_TEST_CLIENT_COMPAT=1 go test -v ./internal/cli -run '^TestClientCoreCompatibility$$' -count=1

ansible-lint:
	ANSIBLE_CONFIG=ansible/ansible.cfg ansible-lint -c .ansible-lint ansible

ansible-syntax:
	ANSIBLE_CONFIG=ansible/ansible.cfg ansible-playbook -i ansible/inventories/example/hosts.yml ansible/playbooks/bootstrap.yml --syntax-check
	ANSIBLE_CONFIG=ansible/ansible.cfg ansible-playbook -i ansible/inventories/example/hosts.yml ansible/playbooks/deploy.yml --syntax-check
	ANSIBLE_CONFIG=ansible/ansible.cfg ansible-playbook -i ansible/inventories/example/hosts.yml ansible/playbooks/security.yml --syntax-check

repo-hygiene:
	./scripts/repo_hygiene_check.sh

templates-validate:
	./scripts/validate_github_templates.sh

actionlint:
	go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -color

docs-pdf:
	./scripts/build_clients_pdf.sh

# View the project site as GitHub Pages serves it: http://127.0.0.1:4173/xraykeeper/
site-serve:
	node tests/site/serve.mjs

# Write the Russian and Chinese pages from the English ones and scripts/site/*.json.
site-translate:
	node scripts/site/translate.mjs

# Check the project site in Chromium (CI also runs WebKit): links, layout, keyboard, contrast, motion and donation addresses.
site-test:
	cd tests/site && npm ci --ignore-scripts --no-audit --no-fund && npx playwright install chromium && npx playwright test --project=chromium

ci-local: repo-hygiene templates-validate fmt-check vet test docker-validate ansible-lint ansible-syntax
	@echo "Local CI checks passed"

.PHONY: e2e-cli e2e-tools
e2e-cli:
	python3 -B tests/e2e/run.py cli

e2e-tools:
	python3 -B tests/e2e/run.py cli --tools

.PHONY: artifact-check-test
artifact-check-test:
	python3 -B -m unittest discover -s tests/ci

.PHONY: e2e-ha
e2e-ha:
	XRAYKEEPER_E2E_HA=1 go test -v -count=1 -run '^TestHAProxyFailover$$' ./internal/deploy
