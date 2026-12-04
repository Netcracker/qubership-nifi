#!/bin/bash -e

generate_random_hex_password() {
    #args -- letters, numbers
    echo "$(tr -dc A-F </dev/urandom | head -c "$1")""$(tr -dc 0-9 </dev/urandom | head -c "$2")" | fold -w 1 | shuf | tr -d '\n'
}

generate_random_password() {
    #args -- letters, numbers, special characters
    echo "$(tr -dc '[:lower:]''[:upper:]' </dev/urandom | head -c "$1")""$(tr -dc 0-9 </dev/urandom | head -c "$2")""\
$(tr -dc '!@#%^*()-+{}=`~,<>./?' </dev/urandom | head -c "$3")" | fold -w 1 | shuf | tr -d '\n'
}

generate_uuid() {
    head=$(head -c 16 /dev/urandom | od -An -t x1 | tr -d ' ')
    echo "${head:0:8}-${head:8:4}-${head:12:4}-${head:16:4}-${head:20:12}"
}

get_next_summary_file_name() {
    current_steps_count=$(find "./test-results/$1" -name "summary_*.txt" | wc -l)
    echo "summary_step$(printf %03d $((current_steps_count + 1))).txt"
}

configure_log_level() {
    local targetPkg="$1"
    local targetLevel="$2"
    local secretId="$3"
    local consulUrl="$4"
    local ns="$5"
    if [ -z "$consulUrl" ]; then
        consulUrl='http://localhost:8500'
    fi
    if [ -z "$ns" ]; then
        ns='local'
    fi
    echo "Configuring log level = $targetLevel for $targetPkg..."
    targetPath=$(echo "logger.$targetPkg" | sed 's|\.|/|g')
    echo "Consul URL = $consulUrl, namespace = $ns, targetPath = $targetPath"
    rm -rf ./consul-put-resp.txt
    respCode=$(curl -X PUT -sS --data "$targetLevel" -w '%{response_code}' -o ./consul-put-resp.txt --header "X-Consul-Token: ${secretId}" \
        "$consulUrl/v1/kv/config/$ns/application/$targetPath")
    echo "Response code = $respCode"
    if [ "$respCode" == "200" ]; then
        echo "Successfully set log level in consul"
        rm -rf ./consul-put-resp.txt
    else
        echo "Failed to set log level in Consul. Response code = $respCode. Error message:"
        cat ./consul-put-resp.txt
        return 1
    fi
}

set_configuration_version() {
    local version="$1"
    local secretId="$2"
    local consulUrl="$3"
    local ns="$4"
    if [ -z "$secretId" ]; then
        secretId=""
    fi
    if [ -z "$consulUrl" ]; then
        consulUrl='http://localhost:8500'
    fi
    if [ -z "$ns" ]; then
        ns='local'
    fi
    echo "Configuring version = $version for restore..."
    rm -rf ./consul-put-ver-resp.txt
    respCode=$(curl -X PUT -sS --data "$version" -w '%{response_code}' -o ./consul-put-ver-resp.txt --header "X-Consul-Token: ${secretId}" \
        "$consulUrl/v1/kv/config/$ns/qubership-nifi/nifi-restore-version")
    echo "Response code = $respCode"
    if [ "$respCode" == "200" ]; then
        echo "Successfully set configuring version in consul"
        rm -rf ./consul-put-ver-resp.txt
    else
        echo "Failed to set version for restore in Consul. Response code = $respCode. Error message:"
        cat ./consul-put-ver-resp.txt
        return 1
    fi
}

get_flow_json_version() {
    local dockerComposePath="$1"
    echo "Getting flow.json version from archive folder..."
    CONF_VERSION=$(docker compose -f "$dockerComposePath" --env-file ./docker.env exec nifi find /opt/nifi/nifi-current/persistent_conf/conf/archive -name "*.json.gz" -type f -exec stat -c "%Y %n" '{}' + | sort '-nr' | head -n 1 | cut -d' ' -f2- | xargs basename)
    export CONF_VERSION
    echo "$CONF_VERSION" >./nifi-conf-version.tmp
}

get_flow_json_version_error() {
    echo "Creating a non-existent version of flow.json.gz..."
    CONF_VERSION_ERROR="20850421T211330+0000_flow.json.gz"
    export CONF_VERSION_ERROR
    echo "$CONF_VERSION_ERROR" >./nifi-conf-version.tmp
}

test_log_level() {
    local targetPkg="$1"
    local targetLevel="$2"
    local resultsDir="$3"
    local containerName="$4"
    local secretId="$5"
    resultsPath="./test-results/$resultsDir"
    echo "Testing Consul logging parameters configuration for package = $targetPkg, level = $targetLevel"
    echo "Results path = $resultsPath"
    configure_log_level "$targetPkg" "$targetLevel" "$secretId" ||
        echo "Consul config failed" >"$resultsPath/failed_consul_config.lst"
    echo "Waiting 20 seconds..."
    sleep 20
    echo "Copying logback.xml..."
    docker cp "$containerName":/opt/nifi/nifi-current/conf/logback.xml "$resultsPath/logback.xml"
    res="0"
    grep "$targetPkg" "$resultsPath/logback.xml" | grep 'logger' | grep "$targetLevel" || res="1"
    summaryFileName=$(get_next_summary_file_name "$resultsDir")
    if [ "$res" == "0" ]; then
        echo "Logback configuration successfully applied"
        echo "| Logging levels configuration                   | Success :white_check_mark: |" >"$resultsPath/$summaryFileName"
    else
        echo "Logback configuration failed to apply"
        echo "NiFi logger config update failed" >"$resultsPath/failed_log_config.lst"
        echo "| Logging levels configuration                   | Failed :x:                 |" >"$resultsPath/$summaryFileName"
    fi
}

check_auxiliary_classpath() {
    local resultsDir="$1"
    local containerName="$2"
    local auxDir="$3"
    if [ -z "$auxDir" ]; then
        auxDir='/opt/nifi/nifi-current/auxiliary-cp'
    fi
    resultsPath="./test-results/$resultsDir"
    logFile="$resultsPath/auxiliary_classpath.log"
    echo "Checking auxiliary classpath in $auxDir of container $containerName..."
    echo "Results path = $resultsPath"
    res="0"
    docker exec "$containerName" sh -c '
        auxDir="$1"
        if [ ! -d "$auxDir" ]; then
            echo "Auxiliary classpath directory $auxDir does not exist"
            exit 1
        fi
        entryCount=0
        rc=0
        for entry in "$auxDir"/*; do
            if [ ! -e "$entry" ] && [ ! -L "$entry" ]; then
                #directory is empty, the glob stayed unexpanded:
                break
            fi
            entryCount=$((entryCount + 1))
            target=$(readlink -f "$entry")
            if [ ! -d "$target" ]; then
                echo "Broken auxiliary classpath entry: $entry -> $target"
                rc=1
                continue
            fi
            if ! ls "$target"/*.jar >/dev/null 2>&1; then
                echo "No JAR files in auxiliary classpath entry: $entry -> $target"
                rc=1
                continue
            fi
            echo "Valid auxiliary classpath entry: $entry -> $target"
        done
        if [ "$entryCount" -eq 0 ]; then
            echo "Auxiliary classpath directory $auxDir is empty"
            rc=1
        fi
        exit "$rc"
    ' sh "$auxDir" >"$logFile" 2>&1 || res="1"
    cat "$logFile"
    summaryFileName=$(get_next_summary_file_name "$resultsDir")
    if [ "$res" == "0" ]; then
        echo "Auxiliary classpath is valid"
        echo "| Auxiliary classpath validation                 | Success :white_check_mark: |" >"$resultsPath/$summaryFileName"
    else
        echo "Auxiliary classpath is invalid"
        echo "Auxiliary classpath validation failed" >"$resultsPath/failed_auxiliary_classpath.lst"
        echo "| Auxiliary classpath validation                 | Failed :x:                 |" >"$resultsPath/$summaryFileName"
    fi
}

check_read_only_root_fs() {
    local resultsDir="$1"
    shift
    resultsPath="./test-results/$resultsDir"
    logFile="$resultsPath/read_only_root_fs.log"
    probeFile='/opt/nifi/nifi-current/read-only-probe'
    echo "Checking that containers $* run with a read-only root filesystem..."
    res="0"
    : >"$logFile"
    for containerName in "$@"; do
        readOnly=$(docker inspect -f '{{.HostConfig.ReadonlyRootfs}}' "$containerName" 2>&1)
        if [ "$readOnly" != "true" ]; then
            echo "Container $containerName: HostConfig.ReadonlyRootfs = $readOnly, expected true" >>"$logFile"
            res="1"
            continue
        fi
        if docker exec "$containerName" touch "$probeFile" >>"$logFile" 2>&1; then
            echo "Container $containerName: created $probeFile, expected a read-only file system error" >>"$logFile"
            docker exec "$containerName" rm -f "$probeFile" >>"$logFile" 2>&1
            res="1"
            continue
        fi
        echo "Container $containerName: root filesystem is read-only" >>"$logFile"
    done
    cat "$logFile"
    summaryFileName=$(get_next_summary_file_name "$resultsDir")
    if [ "$res" == "0" ]; then
        echo "Root filesystem is read-only"
        echo "| Read-only root filesystem check                | Success :white_check_mark: |" >"$resultsPath/$summaryFileName"
    else
        echo "Root filesystem check failed"
        echo "Read-only root filesystem check failed" >"$resultsPath/failed_read_only_root_fs.lst"
        echo "| Read-only root filesystem check                | Failed :x:                 |" >"$resultsPath/$summaryFileName"
    fi
}

prepare_sens_key() {
    echo "Generating temporary sensitive key..."
    NIFI_SENSITIVE_KEY=$(generate_random_password 12 4 4)
    export NIFI_SENSITIVE_KEY
    echo "$NIFI_SENSITIVE_KEY" >./nifi-sens-key.tmp
    #copy sensitive key to local directory for testing:
    install -d -m 0750 ./nifi-sens-key
    install -m 0640 ./nifi-sens-key.tmp ./nifi-sens-key/key
}

prepare_results_dir() {
    local resultsDir="$1"
    echo "Preparing output directory $resultsDir"
    mkdir -p "./test-results/$resultsDir/"
}

start_containers_and_wait() {
    local composeFile="$1"
    local resultsDir="$2"
    local waitTimeout="$3"
    shift 3
    if [ -z "$waitTimeout" ]; then
        echo "Using default timeout = 180 seconds"
        waitTimeout=180
    fi
    local composeArgs=(-f "$composeFile" --env-file ./docker.env)
    echo "Starting containers from $composeFile and waiting up to $waitTimeout seconds for them to become healthy..."
    local waitSuccess="true"
    docker compose "${composeArgs[@]}" up -d --wait --wait-timeout "$waitTimeout" "$@" || waitSuccess="false"
    local summaryFileName
    summaryFileName=$(get_next_summary_file_name "$resultsDir")
    if [ "$waitSuccess" == "false" ]; then
        local logFile="./test-results/$resultsDir/nifi_log_after_wait.log"
        echo "List of containers:"
        docker ps -a
        echo "Container startup failed. Last 500 lines of logs for compose file $composeFile:"
        docker compose "${composeArgs[@]}" logs --tail 500 >"$logFile" 2>&1 || \
            echo "Failed to collect Docker Compose logs." >>"$logFile"
        cat "$logFile"
        echo "Container startup failed" >"./test-results/$resultsDir/failed_nifi_wait.lst"
        echo "| Wait for container start                       | Failed :x:                 |" \
            >"./test-results/$resultsDir/$summaryFileName"
        return 1
    fi
    echo "Wait finished successfully. All containers are up and healthy."
    echo "| Wait for container start                       | Success :white_check_mark: |" \
        >"./test-results/$resultsDir/$summaryFileName"
    return 0
}

generate_tls_passwords() {
    echo "Generating passwords..."
    TRUSTSTORE_PASSWORD=$(generate_random_password 8 4 3)
    KEYSTORE_PASSWORD_NIFI=$(generate_random_password 8 4 3)
    KEYSTORE_PASSWORD_NIFI_REG=$(generate_random_password 8 4 3)
    KEYCLOAK_TLS_PASS=$(generate_random_hex_password 8 4)
    ZK_TLS_PASS=$(generate_random_hex_password 8 4)
    export TRUSTSTORE_PASSWORD
    export KEYSTORE_PASSWORD_NIFI
    export KEYSTORE_PASSWORD_NIFI_REG
    export KEYCLOAK_TLS_PASS
    export ZK_TLS_PASS
    #copy ZK_TLS_PASS to local directory for testing:
    install -d -m 0750 ./nifi-zk-tls-pass
    (umask 027; printf '%s\n' "$ZK_TLS_PASS" >./nifi-zk-tls-pass/client-keystore-password)
    chmod 0640 ./nifi-zk-tls-pass/client-keystore-password
}

create_docker_env_file() {
    echo "Generating environment file for docker-compose..."
    echo "TRUSTSTORE_PASSWORD=$TRUSTSTORE_PASSWORD" >./docker.env
    echo "KEYSTORE_PASSWORD_NIFI=$KEYSTORE_PASSWORD_NIFI" >>./docker.env
    echo "KEYSTORE_PASSWORD_NIFI_REG=$KEYSTORE_PASSWORD_NIFI_REG" >>./docker.env
    DB_PASSWORD=$(generate_random_hex_password 8 4)
    export DB_PASSWORD
    echo "DB_PASSWORD=$DB_PASSWORD" >>./docker.env
    KEYCLOAK_ADMIN_PASSWORD=$(generate_random_hex_password 8 4)
    export KEYCLOAK_ADMIN_PASSWORD
    echo "KEYCLOAK_ADMIN_PASSWORD=$KEYCLOAK_ADMIN_PASSWORD" >>./docker.env
    gitDir="$(pwd)"
    printf 'BASE_DIR=%s\nAUTOTEST_GID=%s\n' "$gitDir" "$(id -g)" >>./docker.env
    echo "KEYCLOAK_TLS_PASS=$KEYCLOAK_TLS_PASS" >>./docker.env
    CONSUL_TOKEN=$(generate_uuid)
    echo "$CONSUL_TOKEN" >./consul-acl-token.tmp
    echo "$CONSUL_TOKEN" >./consul-acl-write-token.tmp
    export CONSUL_TOKEN
    CONSUL_READ_TOKEN=$(generate_uuid)
    echo "$CONSUL_READ_TOKEN" >./consul-acl-read-token.tmp
    export CONSUL_READ_TOKEN
    echo "CONSUL_TOKEN=$CONSUL_TOKEN" >>./docker.env
    echo "CONSUL_READ_TOKEN=$CONSUL_READ_TOKEN" >>./docker.env
    REDIS_PASSWORD=$(generate_random_hex_password 8 4)
    export REDIS_PASSWORD
    echo "REDIS_PASSWORD=$REDIS_PASSWORD" >>./docker.env
    export ZK_TLS_PASS
    echo "ZK_TLS_PASS=$ZK_TLS_PASS" >>./docker.env
}

create_global_vars_file() {
    echo "Generating file with global vars for newman..."
    gitDir="$(pwd)"
    tmp=$(mktemp)
    jq --arg pass "$DB_PASSWORD" --arg redisPass "$REDIS_PASSWORD" \
        '(.values[] | select(.key == "global.db.pass") | .value) = $pass | (.values[] | select(.key == "global.redis.pass") | .value) = $redisPass' \
        "${gitDir}/.github/collections/Global_Vars.postman_globals.json" >"$tmp" &&
        mv "$tmp" "${gitDir}/.github/collections/Global_Vars.postman_globals.json"
}

install_test_volume_files() {
    if (( EUID == 0 )); then
        install "$@"
    elif [[ "${GITHUB_ACTIONS:-}" == true ]]; then
        sudo install "$@"
    else
        local toolkitImage=apache/nifi-toolkit:1.28.1@sha256:7a43836dcc7ac37c5243dd11792da3aaff1b28a1c0e06b41c23cb16118c42652
        docker run --rm --user 0:0 --workdir /volumes --entrypoint install \
            --mount "type=bind,source=$PWD/temp-vol,target=/volumes" "$toolkitImage" "${@#./temp-vol/}"
    fi
}

generate_add_nifi_certs() (
    umask 077
    local workDir
    workDir=$(mktemp -d)
    trap 'rm -rf -- "$workDir"' EXIT
    keytool -genkeypair -alias keycloakCA -keypass "$KEYCLOAK_TLS_PASS" -keystore "$workDir/keycloak.p12" -storetype PKCS12 \
        -storepass "$KEYCLOAK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=keycloakCA" -ext bc:c
    keytool -genkeypair  -alias keycloakServer -keypass "$KEYCLOAK_TLS_PASS" -keystore "$workDir/keycloak.p12" -storetype PKCS12 \
        -storepass "$KEYCLOAK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=keycloak" -signer keycloakCA -signerkeypass \
        "$KEYCLOAK_TLS_PASS" -ext SAN=dns:keycloak,dns:localhost
    keytool -importkeystore -srckeystore "$workDir/keycloak.p12" -destkeystore "$workDir/keycloak-server.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$KEYCLOAK_TLS_PASS" -deststorepass "$KEYCLOAK_TLS_PASS" -srcalias \
        keycloakServer -destalias keycloakServer -srckeypass "$KEYCLOAK_TLS_PASS" -destkeypass "$KEYCLOAK_TLS_PASS"
    keytool -exportcert -keystore "$workDir/keycloak.p12" -storetype PKCS12 -storepass "$KEYCLOAK_TLS_PASS" -alias keycloakCA -rfc \
        -file "$workDir/keycloak-ca.cer"
    keytool -importcert -keystore "$workDir/keycloak-server.p12" -storetype PKCS12 -storepass "$KEYCLOAK_TLS_PASS" \
        -file "$workDir/keycloak-ca.cer" -alias keycloak-ca-cer -noprompt
    install -m 0644 "$workDir/keycloak-ca.cer" ./temp-vol/tls-cert/ca/
    install -m 0640 "$workDir/keycloak-server.p12" ./temp-vol/keycloak-tls/
)

generate_zookeeper_certs() (
    umask 077
    local workDir
    workDir=$(mktemp -d ./temp-vol/.zk-certs.XXXXXX)
    trap 'rm -rf -- "$workDir"' EXIT
    #Zookeeper CA:
    keytool -genkeypair -alias zkCA -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=zkCA" -ext bc:c
    #Zookeeper server key pair:
    keytool -genkeypair -alias zkServer1 -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=zookeeper" -signer zkCA -signerkeypass \
        "$ZK_TLS_PASS" -ext SAN=dns:zookeeper,dns:localhost
    #Zookeeper server quorum key pair:
    keytool -genkeypair -alias zkQuorum1 -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=zookeeper" -signer zkCA -signerkeypass \
        "$ZK_TLS_PASS" -ext SAN=dns:zookeeper,dns:localhost
    #NiFi client key pair 0:
    keytool -genkeypair -alias zkNiFiClient0 -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=nifi-0" -signer zkCA -signerkeypass \
        "$ZK_TLS_PASS" -ext SAN=dns:nifi-0,dns:nifi
    #NiFi client key pair 1:
    keytool -genkeypair -alias zkNiFiClient1 -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=nifi-1" -signer zkCA -signerkeypass \
        "$ZK_TLS_PASS" -ext SAN=dns:nifi-1,dns:nifi
    #NiFi client key pair 2:
    keytool -genkeypair -alias zkNiFiClient2 -keypass "$ZK_TLS_PASS" -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 \
        -storepass "$ZK_TLS_PASS" -keyalg RSA -keysize 2048 -validity 720 -dname "CN=nifi-2" -signer zkCA -signerkeypass \
        "$ZK_TLS_PASS" -ext SAN=dns:nifi-2,dns:nifi

    #Copy server certificate to separate keystore:
    keytool -importkeystore -srckeystore "$workDir/zookeeper-ca-keystore.p12" -destkeystore "$workDir/zookeeper-server.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$ZK_TLS_PASS" -deststorepass "$ZK_TLS_PASS" -srcalias \
        zkServer1 -destalias zkServer1 -srckeypass "$ZK_TLS_PASS" -destkeypass "$ZK_TLS_PASS"
    #Copy server quorum certificate to separate keystore:
    keytool -importkeystore -srckeystore "$workDir/zookeeper-ca-keystore.p12" -destkeystore "$workDir/zookeeper-quorum.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$ZK_TLS_PASS" -deststorepass "$ZK_TLS_PASS" -srcalias \
        zkQuorum1 -destalias zkQuorum1 -srckeypass "$ZK_TLS_PASS" -destkeypass "$ZK_TLS_PASS"
    #Copy nifi client certs to separate keystores:
    keytool -importkeystore -srckeystore "$workDir/zookeeper-ca-keystore.p12" -destkeystore "$workDir/zk-client-nifi-0.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$ZK_TLS_PASS" -deststorepass "$ZK_TLS_PASS" -srcalias \
        zkNiFiClient0 -destalias zkNiFiClient0 -srckeypass "$ZK_TLS_PASS" -destkeypass "$ZK_TLS_PASS"
    #Copy nifi client certs to separate keystores:
    keytool -importkeystore -srckeystore "$workDir/zookeeper-ca-keystore.p12" -destkeystore "$workDir/zk-client-nifi-1.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$ZK_TLS_PASS" -deststorepass "$ZK_TLS_PASS" -srcalias \
        zkNiFiClient1 -destalias zkNiFiClient1 -srckeypass "$ZK_TLS_PASS" -destkeypass "$ZK_TLS_PASS"
    #Copy nifi client certs to separate keystores:
    keytool -importkeystore -srckeystore "$workDir/zookeeper-ca-keystore.p12" -destkeystore "$workDir/zk-client-nifi-2.p12" -srcstoretype PKCS12 \
        -deststoretype PKCS12 -srcstorepass "$ZK_TLS_PASS" -deststorepass "$ZK_TLS_PASS" -srcalias \
        zkNiFiClient2 -destalias zkNiFiClient2 -srckeypass "$ZK_TLS_PASS" -destkeypass "$ZK_TLS_PASS"
    #Export CA certificate:
    keytool -exportcert -keystore "$workDir/zookeeper-ca-keystore.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" -alias zkCA -rfc \
        -file "$workDir/zk-ca.cer"
    #Import CA certificate into server keystore:
    keytool -importcert -keystore "$workDir/zookeeper-server.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    #Import CA certificate into server quorum keystore:
    keytool -importcert -keystore "$workDir/zookeeper-quorum.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    #Import CA certificate into truststore:
    keytool -importcert -keystore "$workDir/zookeeper-truststore.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    #Import CA certificate into nifi client keystores:
    keytool -importcert -keystore "$workDir/zk-client-nifi-0.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    keytool -importcert -keystore "$workDir/zk-client-nifi-1.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    keytool -importcert -keystore "$workDir/zk-client-nifi-2.p12" -storetype PKCS12 -storepass "$ZK_TLS_PASS" \
        -file "$workDir/zk-ca.cer" -alias zk-ca-cer -noprompt
    install -m 0644 "$workDir/zk-ca.cer" ./temp-vol/tls-cert/ca/
    install_test_volume_files -o 1000 -g 1000 -m 0600 "$workDir/zookeeper-server.p12" \
        "$workDir/zookeeper-quorum.p12" "$workDir/zookeeper-truststore.p12" ./temp-vol/zk-tls/
    install -m 0640 "$workDir/zk-client-nifi-"*.p12 ./temp-vol/zk-clients/
)

prepare_zookeeper_configuration() (
    umask 077
    local sourceDir="$1" workDir
    workDir=$(mktemp -d ./temp-vol/.zk-conf.XXXXXX)
    trap 'rm -rf -- "$workDir"' EXIT
    cp "$sourceDir"/*.* "$workDir/"
    sed -i -E "s/^(ssl\.(quorum\.)?(keyStore|trustStore)\.password)=.*/\1=$ZK_TLS_PASS/" "$workDir/zoo.cfg"
    if [ -f "$workDir/client.cfg" ]; then
        sed -i -E "s/^(zookeeper\.ssl\.(keyStore|trustStore)\.password)=.*/\1=$ZK_TLS_PASS/" "$workDir/client.cfg"
    fi
    install_test_volume_files -d -o 1000 -g 1000 -m 0700 ./temp-vol/zk-conf
    install_test_volume_files -o 1000 -g 1000 -m 0600 "$workDir"/*.* ./temp-vol/zk-conf/
)

install_test_python_extensions() (
    local workDir
    workDir=$(mktemp -d ./temp-vol/.python-extensions.XXXXXX)
    trap 'rm -rf -- "$workDir"' EXIT
    cp .github/configuration/python-extensions/*.py "$workDir/"
    install_test_volume_files -d -o 10001 -g 0 -m 0750 ./temp-vol/nifi/per-conf/python_extensions
    install_test_volume_files -o 10001 -g 0 -m 0640 "$workDir"/*.py ./temp-vol/nifi/per-conf/python_extensions/
)

setup_env_before_tests() {
    local runMode="$1"
    local copyTestNARs="$2"
    if [ -z "$copyTestNARs" ]; then
        #by default, copy test NARs:
        copyTestNARs="true"
    fi
    #generic case:
    prepare_sens_key
    prepare_results_dir "$runMode"
    generate_tls_passwords
    create_docker_env_file
    if [[ "$runMode" == "oidc"* ]]; then
        create_global_vars_file
    fi
    install -d -m 0700 ./temp-vol
    install -d -m 0755 ./temp-vol/tls-cert/ca
    # The toolkit runs as UID 1000. The runner and TLS consumers read its exports through the runner's group.
    local runnerGroup
    runnerGroup=$(id -g)
    install_test_volume_files -d -o 1000 -g "$runnerGroup" -m 2750 ./temp-vol/tls-cert \
        ./temp-vol/tls-cert/{nifi,nifi-registry,pwd,newman,newman/nifi}

    if [[ "$runMode" == "oidc"* || "$runMode" == "cluster"* ]]; then
        install -d -m 0700 ./temp-vol/pg-db
        install -d -m 0750 ./temp-vol/keycloak-tls
        generate_add_nifi_certs
    fi
    if [[ "$runMode" == "cluster"* ]]; then
        install_test_volume_files -d -o 1000 -g "$runnerGroup" -m 2750 ./temp-vol/tls-cert/qubership-nifi-{0,1,2}
        install_test_volume_files -d -o 10001 -g 0 -m 0750 ./temp-vol/nifi-{0,1,2}/per-conf
        if [[ "$runMode" == "cluster-statefulset"* ]]; then
            local zkConfigDir=".github/configuration/zookeeper"
            if [[ "$runMode" == "cluster-statefulset-acl" ]]; then
                zkConfigDir+="-acl"
            fi
            prepare_zookeeper_configuration "$zkConfigDir"
            install_test_volume_files -d -o 1000 -g 1000 -m 0700 ./temp-vol/zk-tls
            install -d -m 0750 ./temp-vol/zk-clients
            generate_zookeeper_certs
        fi
    else
        install_test_volume_files -d -o "$(id -u)" -g "$runnerGroup" -m 0755 \
            ./temp-vol/nifi ./temp-vol/nifi/extensions
        install_test_volume_files -d -o 10001 -g 0 -m 0750 ./temp-vol/nifi/per-conf
        if [ "$copyTestNARs" == "true" ]; then
            if find qubership-test-bundle/qubership-nifi-test-nar/target -maxdepth 1 \
            -type f -name 'qubership-nifi-test-nar-*.nar' -print -quit | grep -q .; then
                echo "Copying test NARs to extensions directory"
                install -m 0644 qubership-test-bundle/qubership-nifi-test-nar/target/qubership-nifi-test-nar-*.nar \
                    ./temp-vol/nifi/extensions/
            else
                echo "Test NARs not found, skipping copy to extensions directory"
            fi
            echo "Copying test Python processors to python_extensions directory"
            install_test_python_extensions
        else
            echo "Test NARs copying to extensions directory is disabled. copyTestNARs = $copyTestNARs"
        fi
    fi
}

regenerate_consul_token() {
    NEW_CONSUL_TOKEN=$(generate_uuid)
    regex="^CONSUL_TOKEN=.*$"
    if grep -qE "$regex" ./docker.env; then
        sed -i "s/$regex/CONSUL_TOKEN=$NEW_CONSUL_TOKEN/" ./docker.env
    else
        echo "CONSUL_TOKEN=$NEW_CONSUL_TOKEN" >>./docker.env
    fi
}

check_container_not_started() {
    local logMessage="$1"
    local containerName="$2"
    local composeFile="$3"
    local resultsDir="$4"
    local timeout="$5"

    if [ -z "$timeout" ]; then
        echo "Using default timeout = 30 seconds"
        timeout=30
    fi

    startTime=$(date +%s)
    endTime=$((startTime + timeout))
    remainingTime="$timeout"
    res=1
    while [ "$res" != "0" ]; do
        echo "Waiting for container $containerName to be available, remaining time = $remainingTime"
        res=0
        logs=$(docker compose -f "$composeFile" --env-file ./docker.env logs) || {
            res="$?"
            echo "Failed to get logs from $containerName, continue waiting..."
        }
        if [ "$res" == "0" ]; then
            if echo "$logs" | grep -E "$logMessage"; then
                echo "Message '$logMessage' found in container logs '$containerName'."
            else
                echo "Message '$logMessage' not found in container logs '$containerName'."
                res="1"
            fi
        fi
        echo ""
        currentTime=$(date +%s)
        remainingTime=$((endTime - currentTime))
        if ((currentTime > endTime)); then
            echo "ERROR: timeout reached; failed to wait"
            echo "Wait failed, nifi container not available. Last 500 lines of logs for container:"
            echo "resultsDir=$resultsDir"
            docker compose -f "$composeFile" --env-file ./docker.env logs -n 1000 >./nifi_log_tmp.lst
            cat ./nifi_log_tmp.lst
            echo "Wait failed, nifi not available" >"./test-results/$resultsDir/failed_nifi_wait.lst"
            mv ./nifi_log_tmp.lst "./test-results/$resultsDir/nifi_log_after_wait.log"
            echo "| Wait expected error message in container logs                       | Failed :x:                 |" >"./test-results/$resultsDir/$summaryFileName"
            return 1
        fi
        sleep 2
    done
    echo "Wait finished successfully. Expected log message found."
    summaryFileName=$(get_next_summary_file_name "$resultsDir")
    echo "| Wait expected error message in container logs                 | Success :white_check_mark: |" >"./test-results/$resultsDir/$summaryFileName"
    return 0
}
