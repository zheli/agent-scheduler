BINARY := bin/agent-scheduler
INSTALL_DIR := $(HOME)/.local/bin
SYSTEMD_USER_DIR := $(HOME)/.config/systemd/user

.PHONY: build test vet run install-user clean

build:
	@mkdir -p bin
	go build -trimpath -o $(BINARY) ./cmd/agent-scheduler

test:
	go test -race -v ./...

vet:
	go vet ./...

run: build
	./$(BINARY)

install-user: build
	@mkdir -p $(INSTALL_DIR) $(SYSTEMD_USER_DIR)
	install -m 0755 $(BINARY) $(INSTALL_DIR)/agent-scheduler
	install -m 0644 contrib/agent-scheduler.service $(SYSTEMD_USER_DIR)/agent-scheduler.service
	@echo "Installed to $(INSTALL_DIR)/agent-scheduler"
	@echo "Run: systemctl --user daemon-reload && systemctl --user enable --now agent-scheduler"

clean:
	rm -rf bin
