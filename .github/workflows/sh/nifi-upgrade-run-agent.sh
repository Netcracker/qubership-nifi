#!/bin/bash
# Runs nifi-upgrade-agent.sh as the agent user, in the copy of the repository in its home directory, then stops the
# processes of the agent user that still run. Exits with the exit status of the agent, or with 1 when it cannot stop
# the processes.
#
# --preserve-env with a list passes the variables through the environment, because a value on the sudo command line
# shows in ps to every user while sudo runs. sudo replaces PATH with secure_path, so AGENT_PATH carries the PATH of
# the agent. XDG_CONFIG_HOME of the runner user still reaches the agent and points into the runner home, which the
# agent user cannot write, so the XDG directories are set to the home directory of the agent user.
#
# Environment:
#   JAVA_HOME                       JDK that the agent runs Maven with
#   NIFI_VERSION, NIFI_DIGEST       target Apache NiFi version and the digest of its image
#   REPORT_FILE                     file that the agent writes its report to
#   GITHUB_ACTOR, GITHUB_TOKEN      credentials for GitHub Packages, read by the Maven settings of setup-java
#   OPENAI_API_KEY                  OpenAI API key, read by opencode
#   AGENT_USER                      user that runs the agent, nifi-agent by default
#   AGENT_PATH                      PATH of the agent, JAVA_HOME/bin:/usr/local/bin:/usr/bin:/bin by default

set -euo pipefail

AGENT_USER="${AGENT_USER:-nifi-agent}"
export CI=true AGENT_PATH="${AGENT_PATH:-$JAVA_HOME/bin:/usr/local/bin:/usr/bin:/bin}"

# Stops every process of the agent user. A process can start another one while pkill runs, so pkill runs again until
# pgrep finds none, up to 10 times.
stop_agent_processes() {
    local status
    for _ in {1..10}; do
        # pkill also fails when there is nothing to stop, so pgrep decides whether a process is left. -U matches the
        # real user, which stays the same when a process runs a setuid program.
        sudo pkill -KILL -U "$AGENT_USER" || true
        status=0
        pgrep -U "$AGENT_USER" >/dev/null || status=$?
        if [ "$status" -eq 1 ]; then
            return 0
        fi
        if [ "$status" -gt 1 ]; then
            echo "::error::Cannot check the remaining processes of $AGENT_USER: pgrep exited with status $status."
            return 1
        fi
        sleep 1
    done
    echo "::error::Cannot stop the remaining processes of $AGENT_USER."
    return 1
}

AGENT_STATUS=0
sudo -u "$AGENT_USER" -H \
    --preserve-env=CI,JAVA_HOME,AGENT_PATH,NIFI_VERSION,NIFI_DIGEST,REPORT_FILE,GITHUB_ACTOR,GITHUB_TOKEN,OPENAI_API_KEY \
    bash -c 'export PATH="$AGENT_PATH" XDG_CONFIG_HOME="$HOME/.config" XDG_DATA_HOME="$HOME/.local/share" \
            XDG_CACHE_HOME="$HOME/.cache" XDG_STATE_HOME="$HOME/.local/state"
        cd ~/repo && exec bash .github/workflows/sh/nifi-upgrade-agent.sh' || AGENT_STATUS=$?
stop_agent_processes
if [ -n "${GITHUB_OUTPUT:-}" ]; then
    echo "processes-stopped=true" >>"$GITHUB_OUTPUT"
fi
exit "$AGENT_STATUS"
