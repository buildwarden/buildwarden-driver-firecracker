# The driver's lint and test, until its extraction brings the real targets.
# With no go.mod yet each says so and passes, as CI's go job does; with one,
# each runs what that job runs, so a go.mod is never passed unchecked.

.PHONY: lint test

ifeq ($(wildcard go.mod),)
lint test:
	@echo "no go.mod yet: nothing to $(if $(filter lint,$@),vet,test)"
else
lint:
	go vet ./...

test:
	go test ./...
endif
