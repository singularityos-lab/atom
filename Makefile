BIN := sinit
FOUNDATION ?= foundation
FOUNDATIONC ?= foundationc

.PHONY: all build static test check clean

all: build

build:
	$(FOUNDATION) build . -o $(BIN)

static:
	$(FOUNDATION) check .
	scripts/static.sh $(BIN)

test:
	$(FOUNDATION) test .

check:
	$(FOUNDATIONC) format --check .
	$(FOUNDATIONC) lint .

clean:
	rm -f $(BIN)
