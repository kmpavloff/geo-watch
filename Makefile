# geo-watch — сборка, дистрибутив и его раздача.
#
#   make build      собрать ./geo-watch под эту машину (для install.sh --local)
#   make test       go vet + go test
#   make dist       дистрибутив в dist/: архивы amd64 и arm64, install.sh, VERSION, контрольные суммы
#   make image      build/image.tar — образ сайта раздачи (nginx-unprivileged + dist/), нужен crane
#   make push       отправить образ в реестр кластера
#   make deploy     push + применить k8s-deploy/overlays/prod — https://geo-watch.4qube.ru
#   make clean
#
# Версия — имя тега git (v1.2.0); без тегов — короткий хеш коммита, с несохранёнными правками — суффикс -dirty.

VERSION ?= $(shell git describe --tags --always --dirty)
ARCHES   := amd64 arm64
DIST     := dist
BUILD    := build
LDFLAGS  := -s -w -X main.version=$(VERSION)

# Реестр кластера microk8s: с рабочей машины узел виден как 192.168.1.201, изнутри кластера — localhost:32000.
REGISTRY   ?= 192.168.1.201:32000
IMAGE      ?= geo-watch-dist
IMAGE_REF  := $(REGISTRY)/$(IMAGE):$(VERSION)
BASE_IMAGE ?= nginxinc/nginx-unprivileged:1.29-alpine
OVERLAY    := k8s-deploy/overlays/prod
NAMESPACE  := geo-watch-prod

ARCHIVES  := $(ARCHES:%=$(DIST)/geo-watch_$(VERSION)_linux_%.tar.gz)
CHECKSUMS := $(DIST)/geo-watch_$(VERSION)_checksums.txt

.PHONY: build test dist image push deploy clean version
.DELETE_ON_ERROR:

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o geo-watch .

test:
	go vet ./...
	go test ./...

# Каталог dist/ целиком публикуется как сайт раздачи и как ресурсы GitHub Release.
dist:
	rm -rf $(DIST) $(BUILD)
	mkdir -p $(DIST)
	set -e; for arch in $(ARCHES); do \
		name=geo-watch_$(VERSION)_linux_$$arch; \
		dir=$(BUILD)/$$name; \
		mkdir -p $$dir/packaging; \
		GOOS=linux GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $$dir/geo-watch .; \
		install -m 0755 install.sh $$dir/install.sh; \
		install -m 0644 README.md $$dir/README.md; \
		install -m 0644 packaging/geo-watch.service packaging/geo-watch.default $$dir/packaging/; \
		tar -C $(BUILD) -czf $(DIST)/$$name.tar.gz $$name; \
	done
	echo $(VERSION) > $(DIST)/VERSION
	install -m 0644 install.sh $(DIST)/install.sh
	cd $(DIST) && sha256sum $(notdir $(ARCHIVES)) install.sh > $(notdir $(CHECKSUMS))

# Образ = базовый nginx-unprivileged + один слой с dist/ в /usr/share/nginx/html.
image: dist
	mkdir -p $(BUILD)/rootfs/usr/share/nginx/html
	cp $(DIST)/VERSION $(DIST)/install.sh $(ARCHIVES) $(CHECKSUMS) $(BUILD)/rootfs/usr/share/nginx/html/
	tar -C $(BUILD)/rootfs --owner=0 --group=0 --numeric-owner -cf $(BUILD)/html.tar usr
	crane append -b $(BASE_IMAGE) -f $(BUILD)/html.tar -o $(BUILD)/image.tar -t $(IMAGE_REF)

push: image
	crane push --insecure $(BUILD)/image.tar $(IMAGE_REF)

# deploy прописывает версию в kustomization.yaml — закоммитьте её вместе с релизом.
deploy: push
	sed -i -E 's/^([[:space:]]*newTag:).*/\1 $(VERSION)/' $(OVERLAY)/kustomization.yaml
	grep -q '[[:space:]]newTag: $(VERSION)$$' $(OVERLAY)/kustomization.yaml
	kubectl apply -k $(OVERLAY)/
	kubectl -n $(NAMESPACE) rollout status deployment/$(IMAGE) --timeout=120s

clean:
	rm -rf $(DIST) $(BUILD) geo-watch

version:
	@echo $(VERSION)
