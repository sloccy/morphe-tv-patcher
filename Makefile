# What CI checks, and a real run from end to end. Tools are kept in .local (never committed).
LOCAL   := $(CURDIR)/.local
SDK     ?= $(or $(ANDROID_HOME),$(LOCAL)/android-sdk)
SDKMANAGER := $(SDK)/cmdline-tools/latest/bin/sdkmanager
KEY     := $(LOCAL)/keys/tvagent-dev.p12
E2E_APPS ?= com.netflix.ninja,com.amazon.amazonvideo.livingroom
# the Android tools, and the system's own java before any other
TOOLS   := ANDROID_HOME=$(SDK) ANDROID_SDK_ROOT=$(SDK) PATH="$(lastword $(sort $(wildcard $(SDK)/build-tools/*))):$$PATH"

.PHONY: check test lint agent e2e tools clean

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
	keytool -genkeypair -keystore $@ -storetype PKCS12 -storepass tvagent -alias k -keyalg RSA -keysize 2048 -validity 10000 -dname CN=tvagent-dev

# Real downloads and real patching, a pretend TV. Needs .local/morphe/morphe.jar. E2E_APPS=all takes every app.
e2e:
	mkdir -p $(LOCAL)/e2e
	$(TOOLS) MORPHE_JAR=$(LOCAL)/morphe/morphe.jar E2E_DATA=$(LOCAL)/e2e E2E_APPS=$(E2E_APPS) \
	  go test -tags live -count=1 -timeout 3h -v ./e2e

tools: $(LOCAL)/morphe/morphe.jar ## what agent and e2e need, in .local: the newest Morphe CLI, and the Android SDK packages (asks for their licences)
	@test -x $(SDKMANAGER) || { echo "Unpack the \"command line tools\" from https://developer.android.com/studio#command-line-tools-only as $(SDK)/cmdline-tools/latest, then run make tools again."; exit 1; }
	$(SDKMANAGER) --sdk_root=$(SDK) "platforms;android-30" "platforms;android-35" "build-tools;35.0.0"

# checked against the checksum GitHub reports for it, as the image build does
$(LOCAL)/morphe/morphe.jar:
	mkdir -p $(@D)
	curl -fsSL https://api.github.com/repos/MorpheApp/morphe-cli/releases/latest \
	  | jq -r '.assets[] | select(.name | test("desktop-.*-all[.]jar$$")) | "url = \(.browser_download_url)", "# \(.digest | ltrimstr("sha256:"))  $@.part"' > $@.release
	curl -fsSL -o $@.part -K $@.release
	sed -n 's/^# //p' $@.release | sha256sum -c -
	mv $@.part $@; rm $@.release

clean:
	rm -rf $(LOCAL)/e2e tvagent/out tv-patcher
