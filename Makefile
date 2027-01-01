# What CI checks, and a real run from end to end. Tools are kept in .local (never committed).
LOCAL   := $(CURDIR)/.local
SDK     ?= $(or $(ANDROID_HOME),$(LOCAL)/android-sdk)
KEY     := $(LOCAL)/keys/tvagent-dev.p12
E2E_APPS ?= com.netflix.ninja,com.amazon.amazonvideo.livingroom
# the Android tools, and the system's own java before any other
TOOLS   := ANDROID_HOME=$(SDK) ANDROID_SDK_ROOT=$(SDK) PATH="$(lastword $(sort $(wildcard $(SDK)/build-tools/*))):$$PATH"

.PHONY: check test lint agent e2e clean

check: lint test ## everything CI checks

test:
	go vet ./... && go test -race ./...

lint:
	golangci-lint run

agent: $(KEY) ## the TV app, signed with a local key, and its checks
	$(TOOLS) tvagent/check-min-sdk.sh
	$(TOOLS) TVAGENT_KEYSTORE=$(KEY) TVAGENT_KEYSTORE_PASS=tvagent tvagent/build.sh
	TVAGENT_APK=$(CURDIR)/tvagent/out/tvagent.apk go test -count=1 -run TestTheBuiltAPKIsTheAgent ./internal/agentapi

$(KEY):
	mkdir -p $(@D)
	keytool -genkeypair -keystore $@ -storetype PKCS12 -storepass tvagent -alias tvagent -keyalg RSA -keysize 2048 -validity 10000 -dname CN=tvagent-dev

# Real downloads and real patching, a pretend TV. Needs .local/morphe/morphe.jar. E2E_APPS=all takes every app.
e2e:
	mkdir -p $(LOCAL)/e2e
	$(TOOLS) MORPHE_JAR=$(LOCAL)/morphe/morphe.jar E2E_DATA=$(LOCAL)/e2e E2E_APPS=$(E2E_APPS) \
	  go test -tags live -count=1 -timeout 3h -v ./e2e

clean:
	rm -rf $(LOCAL)/e2e tvagent/out tv-patcher
