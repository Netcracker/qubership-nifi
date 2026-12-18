#!/bin/bash -e

# shellcheck source=/dev/null
# shellcheck disable=SC2034

#tls-toolkit marks basicConstraints on the CA it generates as non-critical, which strict X.509 verifiers reject.
#tls-toolkit reuses nifi-cert.pem and nifi-key.key when they already exist in its output directory,
#so the CA is generated here with critical basicConstraints (CA:true) and the same subject as the toolkit default.
#Callers must stop on a non-zero return: otherwise tls-toolkit silently generates its own non-critical CA.
generate_ca_cert() {
    local targetDir="$1"
    echo "Generating CA certificate in $targetDir..."
    openssl genrsa -out "$targetDir/nifi-key.key" 2048 || return 1
    openssl req -x509 -new -key "$targetDir/nifi-key.key" -sha256 -days 825 -out "$targetDir/nifi-cert.pem" \
        -config <(
            cat <<EOF
[req]
distinguished_name = dn
x509_extensions = v3_ca
prompt = no
[dn]
OU = NIFI
CN = localhost
[v3_ca]
basicConstraints = critical,CA:true
keyUsage = critical,digitalSignature,keyCertSign,cRLSign
subjectKeyIdentifier = hash
EOF
        ) || return 1
}

generate_tls_identity() {
    local targetDir="$1" hostname="$2" alternativeNames="$3" keystorePassword="$4"
    mkdir -p "$targetDir"
    cp "$workDir/nifi-cert.pem" "$workDir/nifi-key.key" "$targetDir/"
    "$NIFI_TOOLKIT_HOME"/bin/tls-toolkit.sh standalone -n "$hostname" --subjectAlternativeNames "$alternativeNames" \
        -C "CN=admin, OU=NIFI" -P "$TRUSTSTORE_PASSWORD" -S "$keystorePassword" -o "$targetDir"
    keytool -importkeystore -srckeystore "$targetDir/$hostname/keystore.jks" \
        -srcstorepass "$keystorePassword" -srcstoretype JKS -deststoretype PKCS12 \
        -destkeystore "$targetDir/keystore.p12" -deststorepass "$keystorePassword"
    keytool -importkeystore -srckeystore "$targetDir/$hostname/truststore.jks" \
        -srcstorepass "$TRUSTSTORE_PASSWORD" -srcstoretype JKS -deststoretype PKCS12 \
        -destkeystore "$targetDir/truststore.p12" -deststorepass "$TRUSTSTORE_PASSWORD"
}

publish_tls_identity() {
    local sourceDir="$1" targetDir="$2"
    install -m 0640 "$sourceDir/keystore.p12" "$sourceDir/truststore.p12" \
        "$sourceDir/nifi-cert.pem" "$sourceDir/CN=admin_OU=NIFI.p12" "$sourceDir/CN=admin_OU=NIFI.password" "$targetDir/"
}

generate_test_certs() (
    umask 077
    local workDir node hostname clientDir clientPassword
    workDir=$(mktemp -d)
    trap 'rm -rf -- "$workDir"' EXIT
    generate_ca_cert "$workDir"

    if [ "$IS_CLUSTER" = true ]; then
        for node in 0 1 2; do
            hostname="qubership-nifi-$node"
            generate_tls_identity "$workDir/$hostname" "$hostname.local" \
                "localhost,$hostname,$hostname.local" "$KEYSTORE_PASSWORD_NIFI"
            publish_tls_identity "$workDir/$hostname" "/tmp/tls-certs/$hostname"
        done
        clientDir="$workDir/qubership-nifi-0"
        install -m 0640 "$clientDir/nifi-cert.pem" "$clientDir/CN=admin_OU=NIFI.p12" \
            "$clientDir/CN=admin_OU=NIFI.password" /tmp/tls-certs/nifi/
    else
        clientDir="$workDir/nifi"
        generate_tls_identity "$clientDir" localhost nifi "$KEYSTORE_PASSWORD_NIFI"
        publish_tls_identity "$clientDir" /tmp/tls-certs/nifi
    fi

    generate_tls_identity "$workDir/nifi-registry" localhost nifi-registry "$KEYSTORE_PASSWORD_NIFI_REG"
    publish_tls_identity "$workDir/nifi-registry" /tmp/tls-certs/nifi-registry

    printf '%s\n' "$KEYSTORE_PASSWORD_NIFI" >"$workDir/keystore-nifi.pass"
    printf '%s\n' "$TRUSTSTORE_PASSWORD" >"$workDir/truststore.pass"
    install -m 0640 "$workDir/keystore-nifi.pass" "$workDir/truststore.pass" /tmp/tls-certs/pwd/

    install -m 0640 "$clientDir/nifi-cert.pem" "$clientDir/CN=admin_OU=NIFI.p12" /tmp/tls-certs/newman/nifi/
    clientPassword=$(<"$clientDir/CN=admin_OU=NIFI.password")
    jq -n --arg passphrase "$clientPassword" '[
        {name: "localhost-nifi", matches: ["https://localhost:8080/*"]},
        {name: "localhost-nifi-registry", matches: ["https://localhost:18080/*"]}
    ] | map(. + {pfx: {src: "/tmp/tls-certs/nifi/CN=admin_OU=NIFI.p12"}, passphrase: $passphrase})' \
        >"$workDir/newman-tls-config.json"
    # Publish the Newman configuration after all certificates are available.
    install -m 0640 "$workDir/newman-tls-config.json" /tmp/tls-certs/newman/.newman-tls-config.json.tmp
    mv -f /tmp/tls-certs/newman/.newman-tls-config.json.tmp /tmp/tls-certs/newman/newman-tls-config.json
)

create_consul_policy_and_token() {
    local defaultSecretId="$1"
    local policyFile="$2"
    local tokenMode="$3"
    local aclToken="$4"

    echo "Create policy for token from file - $policyFile"
    resp_code=$(eval curl --request PUT -sS -w '%{response_code}' -o ./create-policy-resp-"$policyFile".json -H '"X-Consul-Token: $defaultSecretId"' \
        --data @/tmp/tls-scripts/"$policyFile" --connect-timeout 5 --max-time 10 "http://$consulHostname:8500/v1/acl/policy")
    if [ "$resp_code" != '200' ]; then
        echo "Error: Error creating policy for NiFi in Consul response with code = $resp_code and body: "
        cat ./create-policy-resp-"$policyFile".json
    fi
    policyId=$(<./create-policy-resp-"$policyFile".json jq -r '.ID')

    touch ./create-token-request-"$tokenMode".json
    jq --arg polId "$policyId" --arg consulToken "$aclToken" \
        '.Policies += [{"ID": $polId}] | .SecretID = $consulToken' /tmp/tls-scripts/create-token-template.json >./create-token-request-"$tokenMode".json

    echo "Create ACL $tokenMode token for NiFi"
    resp_code=$(eval curl --request PUT -sS -w '%{response_code}' -o ./create-token-resp-"$tokenMode".json -H '"X-Consul-Token: $defaultSecretId"' \
        --data @./create-token-request-"$tokenMode".json --connect-timeout 5 --max-time 10 "http://$consulHostname:8500/v1/acl/token")
    if [ "$resp_code" != '200' ]; then
        echo "Error: Error creating token for NiFi in Consul response with code = $resp_code and body: "
        cat ./create-token-resp-"$tokenMode".json
    fi

    echo "ACL $tokenMode successfully created"
}

generate_consul_token() {
    local consulHostname=${CONSUL_HOSTNAME}
    echo "Generating consul token for NiFi..."
    #Consul keeps its ACL state across compose runs, and the upgrade scenario starts the same
    #compose file twice. If the token from the first run is still there, there is nothing to do:
    #bootstrap would be refused with 403 and fail this container.
    resp_code=$(curl --request GET -sS -w '%{response_code}' -o ./self-token-resp.json \
        -H "X-Consul-Token: ${CONSUL_TOKEN}" --connect-timeout 5 --max-time 10 \
        "http://$consulHostname:8500/v1/acl/token/self")
    if [ "$resp_code" == '200' ]; then
        rm -rf ./self-token-resp.json
        echo "ACL token for NiFi already exists, skipping bootstrap"
        return 0
    fi
    resp_code=$(curl --request PUT -sS -w '%{response_code}' -o ./bootstrap-token-resp.json \
        --connect-timeout 5 --max-time 10 "http://$consulHostname:8500/v1/acl/bootstrap")
    if [ "$resp_code" != '200' ]; then
        echo "Consul ACL bootstrap failed with response code $resp_code:"
        cat ./bootstrap-token-resp.json
        return 1
    fi
    defaultSecretId=$(<./bootstrap-token-resp.json jq -r '.SecretID')

    create_consul_policy_and_token "$defaultSecretId" "create-policy-request.json" "write" "$CONSUL_TOKEN"
    create_consul_policy_and_token "$defaultSecretId" "create-read-policy-request.json" "read" "$CONSUL_READ_TOKEN"

    echo "ACL Tokens for NiFi created"
}

set -e
if [ ! -f /tmp/tls-certs/newman/newman-tls-config.json ]; then
    generate_test_certs
fi
if [ "$CONSUL_ACL_ENABLED" == "true" ]; then
    generate_consul_token
fi
