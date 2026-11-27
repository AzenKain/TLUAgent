.DEFAULT_GOAL := help

ifeq ($(OS),Windows_NT)
	SERVER_BIN := bin\server.exe
	RUN_SERVER := bin\server.exe
	MKDIR_BIN := if not exist bin mkdir bin
	RM_BIN := if exist bin rmdir /s /q bin
	CHECK_DIST_AND_BUILD := if not exist cmd\server\dist\index.html (cd frontend && bun install && bun run build)
else
	SERVER_BIN := bin/server
	RUN_SERVER := ./bin/server
	MKDIR_BIN := mkdir -p bin
	RM_BIN := rm -rf bin
	CHECK_DIST_AND_BUILD := if [ ! -f cmd/server/dist/index.html ]; then cd frontend && bun install && bun run build; fi
endif

.PHONY: help dev dev-backend dev-frontend build-frontend build-backend build run test lint sqlc clean

help:
	@echo TLUAgent Web - Cac lenh chay du an
	@echo   make dev            Khoi chay server Go (tu build frontend neu thieu)
	@echo   make dev-backend    Chay backend Go (go run ./cmd/server)
	@echo   make dev-frontend   Chay frontend Vite HMR (bun run dev)
	@echo   make build-frontend Build React SPA vao cmd/server/dist
	@echo   make build-backend  Bien dich binary Go don le vao bin/
	@echo   make build          Build ca frontend va backend
	@echo   make run            Build va chay file thuc thi san xuat
	@echo   make test           Chay toan bo backend tests
	@echo   make lint           Kiem tra kieu va lint frontend (tsc + oxlint)
	@echo   make sqlc           Sinh ma Go tu cac truy van SQL
	@echo   make clean          Xoa thu muc bin/

dev:
	$(CHECK_DIST_AND_BUILD)
	go run ./cmd/server

dev-backend:
	go run ./cmd/server

dev-frontend:
	cd frontend && bun run dev

build-frontend:
	cd frontend && bun install && bun run build

build-backend:
	$(MKDIR_BIN)
	go build -trimpath -ldflags="-s -w" -o $(SERVER_BIN) ./cmd/server

build: build-frontend build-backend

run: build
	$(RUN_SERVER)

test:
	go test -count=1 ./...

lint:
	cd frontend && bun run check

sqlc:
	sqlc generate

clean:
	$(RM_BIN)
