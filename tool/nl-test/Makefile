.PHONY: test install trial-single-large trial-multiple-small

GOBIN ?= $(HOME)/.local/bin
CONTEXT_WINDOW ?= 25000

test:
	go test ./...

install:
	GOBIN="$(GOBIN)" go install ./cmd/nl-test

trial-single-large:
	sh benchmarks/001_scheduler_trials/round-001/1_collect_script.frozen/run.sh single-large $(CONTEXT_WINDOW)

trial-multiple-small:
	sh benchmarks/001_scheduler_trials/round-001/1_collect_script.frozen/run.sh multiple-small $(CONTEXT_WINDOW)
