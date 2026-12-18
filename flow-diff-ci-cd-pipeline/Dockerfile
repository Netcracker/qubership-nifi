FROM ghcr.io/netcracker/qubership-java-base:25-alpine-2.6.2@sha256:1737e7070bac2bf6c7f15ee46d3d3bd3b2245aea4a0f803f676c4e39c288932b

USER root
RUN apk add --no-cache git=2.54.1-r0 jq=1.8.2-r0

USER 10001
COPY --chown=10001:10001 qubership-nifi-tools/qubership-nifi-flow-diff-cli-deps/target/lib /opt/flow-diff/lib/
RUN mv /opt/flow-diff/lib/qubership-nifi-flow-diff-cli-*.jar /opt/flow-diff/lib/flow-diff-cli.jar
