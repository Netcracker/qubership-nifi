---
name: nifi-upgrade-skill
description: Upgrades Apache NiFi to a target version. Updates scripts, configs, Dockerfile, pom.xml, and checks migration guidance.
---

# NiFi Upgrade Skill

## Prerequisites

`.github/workflows/sh/nifi-upgrade-prepare.sh` needs Docker and must be run before the skill starts. The upgrade
workflow runs it before the agent. Before a manual run of the skill, the user runs it from the repository root, where
`<TARGET_DIGEST>` is the `sha256:<hex>` digest of the `apache/nifi:<TARGET>` image:

```bash
NIFI_VERSION=<TARGET> NIFI_DIGEST=<TARGET_DIGEST> bash .github/workflows/sh/nifi-upgrade-prepare.sh
```

For both `<CURRENT>` and `<TARGET>`, the script creates these directories, where `<VERSION>` is the version:

- `upgrade-temp-data/nifi-files-to-compare/scripts/<VERSION>` and
  `upgrade-temp-data/nifi-files-to-compare/config/<VERSION>`: the files from the Apache NiFi image;
- `upgrade-temp-data/nifi-property-exports/<VERSION>`: the exported component properties.

Don't run the script as part of the skill. If any of these directories is missing, stop and report it.

## 1. Get versions

- Take the **target NiFi version** and its **SHA256 hash** from the `NIFI_VERSION` and `NIFI_DIGEST` environment
  variables. The hash has the `sha256:<hex>` form that `NIFI_VERSION_SHA256` in the Dockerfile uses.

  ```bash
  echo "$NIFI_VERSION $NIFI_DIGEST"
  ```

- When either variable is empty, as in a local run, ask the user for the missing value. Don't proceed without both.
- Get current version from Dockerfile:

```bash
sed -n "s/.*NIFI_VERSION='\([0-9.]*\)'.*/\1/p" ./Dockerfile | head -1
```

## 2. Sync scripts

For each file in `nifi-scripts/` (`secure.sh`, `start.sh`, `common.sh`, `update_cluster_state_management.sh`):

- Diff `upgrade-temp-data/nifi-files-to-compare/scripts/<CURRENT>/<FILE>` vs `<TARGET>/<FILE>`
- Apply differences directly. If file missing in target, keep current and note it.
- Summarize changes at the end (files touched, lines +/-).

## 3. Sync bootstrap.conf

Same diff-and-apply process for `bootstrap.conf` in `nifi-config/`.

## 4. Sync logback-template.xml

Diff `logback.xml` between versions. Apply changes to `qubership-nifi-consul-templates/src/main/resources/logback-template.xml`:

- **New loggers** that suppress extra log noise (level WARN/ERROR/OFF): add them to our template.
- All other changes (level tweaks on loggers not present in our template): note in the final report only, do not apply.

## 5. Sync nifi.properties

Diff `nifi.properties` between versions. Apply relevant changes to these files in `qubership-nifi-consul-templates`:

- `nifi_default.properties`
- `nifi_internal.properties`
- `nifi_internal_comments.properties`

## 6. Update Dockerfile

Replace `NIFI_VERSION` and `NIFI_VERSION_SHA256` with target values.

## 7. Update pom.xml versions

1. Set `<nifi.version>` to target.
2. Create `upgrade-temp-data/nifi-helper-pom.xml` with parent `nifi-redis-bundle:<TARGET>`.
3. Use `mvn help:evaluate -f upgrade-temp-data/nifi-helper-pom.xml -Dexpression=<PROP> -q -DforceStdout`
   to extract and update in `./pom.xml`:
   - `nifi-api.version` becomes `<nifi-api.version>`
   - `jedis.version` becomes `<jedis.version>`
   - `spring.data.redis.version` becomes `<spring.data.redis.version>`

## 8. Migration guidance

Fetch <https://cwiki.apache.org/confluence/display/NIFI/Migration+Guidance>
**directly with WebFetch** (no subagents, they return false negatives).

- Get verbatim sections for every version between current (exclusive) and target (inclusive).
- Re-fetch by name if any version section is missing. Don't conclude "no guidance" without a targeted re-fetch.
- `Grep` the whole repository for removed or renamed properties and processor/service names. Apply changes where matched.

```bash
grep -rn '<term>' \
  qubership-bundle/ qubership-nifi-db-bundle/ qubership-nifi-bulk-redis-service/ \
  qubership-nifi-consul-templates/ nifi-config/ nifi-scripts/ \
  qubership-nifi-common/ qubership-nifi-bundle-common/ \
  qubership-consul/ qubership-nifi-lookup-services/ qubership-nifi-http-bundle/ \
  qubership-nifi-quarkus-consul/ qubership-services/ \
  --include='*.xml' --include='*.json' --include='*.yaml' --include='*.yml' \
  --include='*.properties' --include='*.sh' --include='*.java' 2>/dev/null | grep -v '/target/'
```

- Final summary must classify every guidance item as: **applied** (with paths),
  **not applicable** (with grep evidence), or **user action required**.

## 9. Build and test

Run the build with the tests, but without the tests that need Docker:

```bash
set -o pipefail
mvn -q clean install --batch-mode --no-transfer-progress -Dgpg.skip=true -DexcludedGroups=DockerBased 2>&1 | tail -20
```

The tests tagged `DockerBased` run in the CI of the pull request. Under "Tasks for the reviewer", say that this run
did not run them.

## 10. Compare nifi component properties

Compare the property exports of both versions:

```bash
mvn exec:java -q -f <PROJECT_ROOT>/pom.xml \
  -pl qubership-nifi-tools/qubership-nifi-component-comparator-tool \
  -Dorg.slf4j.simpleLogger.defaultLogLevel=ERROR \
  -Dexec.args="--sourceDir ./upgrade-temp-data/nifi-property-exports/<CURRENT> \
               --targetDir ./upgrade-temp-data/nifi-property-exports/<TARGET> \
               --outputPath ./upgrade-temp-data/nifi-property-comparison \
               --version <TARGET>"
```

`<TARGET_MINOR>` is the minor part of `<TARGET>` (`12` for `2.12.0`). `--version` adds the `_2_<TARGET_MINOR>` suffix
to the names of the mapping files that step 12 copies into the dev scripts.

## 11. Resolve display-name renames

Inspect `./upgrade-temp-data/nifi-property-comparison/NiFiComponentsDelta.csv`.
If "added/deleted" pairs are actually just `Display Name` renames, build `dictionary.yaml`:

```yaml
displayNameMapping:
  - ComponentName:
      Old_Display_Name: New_Display_Name
```

Then put every property marked as `deleted` that is not part of a rename into one of two sections:

- `propertiesToRemoveWhenEmpty` - the property is sensitive. Apache NiFi migrates a sensitive property only when it
  has a value. An empty one is absent from the export, but its descriptor remains, and the orphaned sensitive
  descriptor breaks import, so the descriptor is removed only when the value is empty.
- `propertiesAllowedToDelete` - every other deleted property, removed unconditionally.

Decide by the `sensitive` field of the property in the `<CURRENT>` export:
`upgrade-temp-data/nifi-property-exports/<CURRENT>/<Component Type>/<Component Name>.json`, under
`propertyDescriptors."<Old Api Name>"`, with `Component Type`, `Component Name`, and `Old Api Name` taken from the CSV
row. `true` means `propertiesToRemoveWhenEmpty`; `false` or a missing field means `propertiesAllowedToDelete`.

```bash
jq '.propertyDescriptors["<Old Api Name>"].sensitive' \
  "upgrade-temp-data/nifi-property-exports/<CURRENT>/<Component Type>/<Component Name>.json"
```

A property must be listed in exactly one of the two sections, never both. Who checks the choice depends on the run:

- In a manual run, where the `CI` environment variable is not `true`, ask the user to review the deleted properties
  before continuing. Show the proposed section of each property by component, and for each one ask whether it can be
  removed unconditionally, or whether it is a sensitive property with complex migration logic that must be removed
  only when its value is empty. Move the properties the user corrects.
- In CI, where `CI` is `true`, use the proposed classification to generate the mappings for "Flow exports script".

```yaml
propertiesAllowedToDelete:
  - ComponentName:
      - Old_Display_Name 1
      - Old_Display_Name 2

propertiesToRemoveWhenEmpty:
  - ComponentName:
      - Old_Display_Name 3
```

Put `dictionary.yaml` into `qubership-nifi-tools/qubership-nifi-component-comparator-tool/dictionaries/<TARGET_VER_WITH_UNDERSCORE>`,
where `<TARGET_VER_WITH_UNDERSCORE>` is `<TARGET>` version, where `.` is replaced with `_`.
Then re-run the comparator with `--dictionaryPath qubership-nifi-tools/qubership-nifi-component-comparator-tool/dictionaries/<TARGET_VER_WITH_UNDERSCORE>/dictionary.yaml \
--version <TARGET>`.

## 12. Update dev scripts

The scripts in `dev/update-scripts-flow-2.x` and `dev/update-scripts-prop-2.x` rename and remove properties in
exports made on older NiFi versions. Each upgrade adds one mapping step for the target version, built from the
comparator results of steps 10-11.

The comparator writes an empty mapping as `{ }`, so do not compare the text with `{}`. Use
`jq -e 'length == 0' <file>`, which exits with code 0 when the mapping is empty and 1 when it is not.

Create files and steps only for `<TARGET>`, never for the versions skipped between `<CURRENT>` and `<TARGET>`: an
upgrade from 2.10.0 to 2.12.0 adds step `12` and nothing for 2.11. The scripts apply a step to every export older than
the step, so the one step covers the whole range. Leave the files and steps that already exist for other versions
unchanged, even for a version between `<CURRENT>` and `<TARGET>`.

### Patch upgrade

If `<CURRENT>` and `<TARGET>` differ only in the patch part, as in 2.7.0 to 2.7.2, check each of the four
`*_2_<TARGET_MINOR>.json` files in `./upgrade-temp-data/nifi-property-comparison` with `jq -e 'length == 0' <file>`:

- If all four are empty, change nothing in `dev/`, say so in the final report, and go to step 13.
- Otherwise, show the user the entries and ask how to proceed before changing anything in `dev/`: the files for
  `<TARGET_MINOR>` may already exist there.

### Flow exports script

A flow script entry that removes a property runs before the import, so NiFi's own migration never sees that
property. A property that NiFi converts into a new property on import must stay in the flow, or its value is lost.

1. Identify the removal entries in the mapping files generated by the comparator rerun in "Resolve display-name
   renames":
   - every `null` value in `csPropConfig_2_<TARGET_MINOR>.json` and `procPropConfig_2_<TARGET_MINOR>.json`, which
     removes the property even when it carries a value;
   - every entry in `csRemoveWhenEmptyConfig_2_<TARGET_MINOR>.json` and
     `procRemoveWhenEmptyConfig_2_<TARGET_MINOR>.json`, which removes the descriptor when the property has no value.

   In a manual run (`CI` is not `true`), if there are removal entries, show them in one message grouped by component.
   Ask which properties the flow script must leave for NiFi to migrate, and omit the removals the user declines.
   In CI (`CI` is `true`), include the proposed removals in the mappings for pull request review.

   Before copying the CI mappings, verify that each property classified in "Resolve display-name renames" maps
   its old API name to `null` in the expected file, under the fully qualified `type` from the source component
   export. If an entry is missing, check the dictionary, rerun the comparator, and verify its output again.
   Report any entry you still cannot generate as an incomplete mapping under "Tasks for the reviewer".
2. Copy all four files from `./upgrade-temp-data/nifi-property-comparison` to `dev/update-scripts-flow-2.x`, applying
   the removal decisions above. Copy a file even when it is empty (`jq -e 'length == 0' <file>`), and end every file
   with a newline:
   - `csPropConfig_2_<TARGET_MINOR>.json`
   - `procPropConfig_2_<TARGET_MINOR>.json`
   - `csRemoveWhenEmptyConfig_2_<TARGET_MINOR>.json`
   - `procRemoveWhenEmptyConfig_2_<TARGET_MINOR>.json`

   `updateFlowExports.sh` fails on a step whose `csPropConfig` or `procPropConfig` file is missing.
3. Append `<TARGET_MINOR>` to `local steps=(...)` in `update_properties()` of `updateFlowExports.sh`.
4. Add a `<TARGET>` row to both mapping tables in `dev/update-scripts-flow-2.x/README.md`.

### Controller services script

`upgradeConfig_2_<TARGET_MINOR>.json` holds controller service and reporting task mappings only, and the file exists
only when the target version renamed or removed a controller service or reporting task property.

1. Start with `csPropConfig_2_<TARGET_MINOR>.json` from `./upgrade-temp-data/nifi-property-comparison`. Use the
   `csRemoveWhenEmptyConfig_2_<TARGET_MINOR>.json` file from the same directory to identify conditional removals.
   In the controller service script, a `null` value removes the property even when it carries a value.
   - In a manual run, if the conditional mapping has entries, show them in one message grouped by component and
     ask which the controller service import should remove unconditionally. Merge the entries the user approves.
   - In CI, use `csPropConfig_2_<TARGET_MINOR>.json` alone. If the conditional mapping has entries, ask reviewers
     to decide whether any should also be removed unconditionally by the controller service script.

   Write the result to `./upgrade-temp-data/upgradeConfig_2_<TARGET_MINOR>.json`.
2. If the merged mapping is empty (`jq -e 'length == 0' ./upgrade-temp-data/upgradeConfig_2_<TARGET_MINOR>.json`),
   skip the rest of this section, README included, and say so in the final report.
   The README version range ends at the latest version that has an `upgradeConfig` file.
3. Copy the merged mapping to `dev/update-scripts-prop-2.x/upgradeConfig_2_<TARGET_MINOR>.json`, ending the file
   with a newline.
4. In `analyzeAndUpdateNiFiExports.sh`, copy the blocks of the latest existing version and change them to
   `<TARGET_MINOR>`:
   - the `declare -a listForUpdate_2_<TARGET_MINOR>` line;
   - the export version check that fills `listForUpdate_2_<TARGET_MINOR>`;
   - the `echo "Flow for update 2.<TARGET_MINOR>: "` line;
   - the block that runs `upgradeExports_2_x.sh` with `upgradeConfig_2_<TARGET_MINOR>.json`.
5. In `dev/update-scripts-prop-2.x/README.md`, update the supported version range in the opening sentence and the
   list of mapping files under "Mapping configuration".

### Check the scripts

```bash
bash -n dev/update-scripts-flow-2.x/updateFlowExports.sh
bash -n dev/update-scripts-prop-2.x/analyzeAndUpdateNiFiExports.sh
shellcheck -x -P SCRIPTDIR dev/update-scripts-flow-2.x/updateFlowExports.sh \
  dev/update-scripts-prop-2.x/analyzeAndUpdateNiFiExports.sh
```

Also check each JSON file added or changed in both directories:

```bash
jq -e . <file> >/dev/null
```

In a manual run, list the files added and changed in both directories and the removal entries the user approved
or declined for each script. In CI, if the flow mappings include proposed removals, ask reviewers to validate the
entries in the pull request diff. Group them by component and removal behavior, and ask reviewers to check whether
NiFi needs any of those properties for migration during import.

## 13. Update OpenAPI specification

```bash
mvn exec:java \
  -pl qubership-nifi-tools/qubership-nifi-openapi-enricher
```

## 14. Generate releases notes

Fill in the wiki templates from `docs/template/wiki/` with the versions used in
this upgrade and write the results to `upgrade-temp-data/releases-notes/`.

Versions to substitute:

- `<qubership-nifi.version>` - the **planned qubership-nifi release version** (e.g. `2.9.0`), taken from the
  `QUBERSHIP_NIFI_VERSION` environment variable. When the variable is empty, as in a local run, ask the user for it.
  Don't proceed without it.
- `<nifi.version>` - the target Apache NiFi version (`<TARGET>` from step 1).
- `<previous-nifi.version>` - the current Apache NiFi version (`<CURRENT>` from step 1).
- `<nifi-api.version>` - the `nifi-api.version` property set in `./pom.xml` in step 7.

Steps:

1. Copy `docs/template/wiki/qubership-nifi-Upgrade-Notes-template.md` to
   `upgrade-temp-data/releases-notes/qubership-nifi-<qubership-nifi.version>-Upgrade-Notes.md`.
2. Copy `upgrade-temp-data/nifi-property-comparison/NiFiComponentsDelta.md` (produced in
   steps 10-11) to
   `upgrade-temp-data/releases-notes/Apache-NiFi-<nifi.version>-Component-Properties-Delta.md`.
3. In both files, replace `<qubership-nifi.version>`, `<previous-nifi.version>`,
   `<nifi-api.version>` and `<nifi.version>` with their values.
4. Verify no placeholder is left: `grep -rn '<[a-z-]*\.version>' upgrade-temp-data/releases-notes/`
   must return nothing.

In the final report, list the two generated files and remind the user to publish
them to the [project wiki](https://github.com/Netcracker/qubership-nifi/wiki) - they
are not committed to the repo.
