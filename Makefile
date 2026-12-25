VERSION = v0.4.1
ARCHIVE = box-$(VERSION)-linux-arm64.tar.gz
RUNS ?= 1

demo: .dl/$(ARCHIVE)
	python3 prove.py --runs $(RUNS)

demo-k8s: .dl/$(ARCHIVE)
	python3 prove_k8s.py --runs $(RUNS)

demo-hub: .dl/$(ARCHIVE)
	python3 prove_hub.py

demo-ui: .dl/$(ARCHIVE) demo-ui-down
	CLUSTER=box-demo python3 demo.py

demo-ui-down:
	kind delete cluster --name box-demo

.dl/$(ARCHIVE):
	mkdir -p .dl
	gh release download $(VERSION) --repo strands-agents/box --dir .dl --clobber -p $(ARCHIVE) -p SHA256SUMS.txt
	cd .dl && grep $(ARCHIVE) SHA256SUMS.txt | shasum -a 256 -c - || { rm -f $(ARCHIVE); exit 1; }

.PHONY: demo demo-k8s demo-hub demo-ui demo-ui-down
