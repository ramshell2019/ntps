BIN     := ntpsd
VERSION := 1.3.4
LDFLAGS := -s -w -X ntps/internal/httpapi.Version=$(VERSION)

.PHONY: all test vet linux windows demo clean install

all: test linux windows

# 静态编译，产出可直接拷到内网 Anolis 8.10 使用的单文件
linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o dist/ntpsd-linux-amd64 ./cmd/ntpsd

windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" \
		-o dist/ntpsd-windows-amd64.exe ./cmd/ntpsd

test:
	go test ./...

vet:
	go vet ./...

# 本地预览：无需 chrony，内置模拟数据
demo: windows
	./dist/ntpsd-windows-amd64.exe -config deploy/config.demo.json

install: linux
	./deploy/install.sh ./dist/ntpsd-linux-amd64

clean:
	rm -rf dist data
