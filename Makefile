.PHONY: build start

build:
	mkdir -p bin
	go build -o bin/bot ./cmd/bot

start: build
	./bin/bot
