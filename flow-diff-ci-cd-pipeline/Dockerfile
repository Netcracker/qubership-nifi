FROM ghcr.io/netcracker/qubership-java-base:25-alpine-2.6.3@sha256:08459a175867266059a665a315344249d2dac8f7c6864b55c34831fc6d87de4f

USER root
RUN apk add --no-cache git=2.54.1-r0 jq=1.8.2-r0

USER 10001
COPY --chown=10001:10001 qubership-nifi-tools/qubership-nifi-flow-diff-cli-deps/target/lib /opt/flow-diff/lib/
RUN mv /opt/flow-diff/lib/qubership-nifi-flow-diff-cli-*.jar /opt/flow-diff/lib/flow-diff-cli.jar
