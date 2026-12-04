FUZZTIME ?= 30s

.PHONY: test vet lint fuzz check

test:
	go test -race -v ./...

vet:
	go vet ./...

lint: vet
	staticcheck ./...

# go test -fuzz accepts a single target per run
fuzz:
	go test -run='^$$' -fuzz='^FuzzResolveString$$' -fuzztime=$(FUZZTIME) .
	go test -run='^$$' -fuzz='^FuzzReplaceFilterEscapes$$' -fuzztime=$(FUZZTIME) .
	go test -run='^$$' -fuzz='^FuzzParseFilters$$' -fuzztime=$(FUZZTIME) .
	go test -run='^$$' -fuzz='^FuzzParseResponse$$' -fuzztime=$(FUZZTIME) ./pkg/thirdparty

check: lint test
