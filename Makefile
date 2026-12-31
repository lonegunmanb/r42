.PHONY: test vet lint gate check test-integration

test:
	go test ./... -count=1

vet:
	go vet ./...

lint:
	golangci-lint run

gate:
	go run ./scripts/check-go-quality.go

check:
	go run ./scripts/check-go-quality.go --full

test-integration:
	go run ./scripts/check-go-quality.go --with-integration
