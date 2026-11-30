DSN ?= root:@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4
SQLITE ?= usage.db
ADDR ?= :18080
WS ?= wrk_01KQE6ZT476376EYCQDQ0AMC28

.PHONY: usage stats site serve migrate tunnel-install tunnel-status build vet clean

usage:
	go run ./cmd/usage -dsn '$(DSN)'

stats:
	go run ./cmd/stats -dsn '$(DSN)' -view month
	go run ./cmd/stats -dsn '$(DSN)' -view model
	go run ./cmd/stats -dsn '$(DSN)' -view month-model
	go run ./cmd/stats -dsn '$(DSN)' -view cache
	go run ./cmd/stats -dsn '$(DSN)' -view daily-model -month 2026-08
	go run ./cmd/stats -dsn '$(DSN)' -view deepseek-peak -start 2026-08-17

site:
	go run ./cmd/site -dsn '$(DSN)'

serve:
	go run ./cmd/server -dsn '$(DSN)' -addr $(ADDR)

migrate:
	go run ./cmd/migrate -sqlite $(SQLITE) -dsn '$(DSN)'

tunnel-install:
	install -Dm644 deploy/ocg-mysql-tunnel.service ~/.config/systemd/user/ocg-mysql-tunnel.service
	systemctl --user daemon-reload
	systemctl --user enable --now ocg-mysql-tunnel.service

tunnel-status:
	systemctl --user status ocg-mysql-tunnel.service

build:
	go vet ./...
	go build -o bin/usage ./cmd/usage
	go build -o bin/stats ./cmd/stats
	go build -o bin/site ./cmd/site
	go build -o bin/server ./cmd/server
	go build -o bin/migrate ./cmd/migrate

vet:
	go vet ./...

clean:
	rm -rf bin/ docs/index.html docs/favicon.svg
