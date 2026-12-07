/*
 * Copyright 2020-2025 NetCracker Technology Corporation
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.qubership.nifi.tools.export;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import org.junit.jupiter.api.Assertions;
import org.junit.jupiter.api.Tag;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

import java.io.File;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;

/**
 * Integration tests that spin up a real NiFi container via TestContainers,
 * run the full Main pipeline, and verify the output file structure.
 * These tests require Docker and take several minutes each.
 */
@Tag("DockerBased")
class ExportApiToolMainIT {

    private static final ObjectMapper MAPPER = new ObjectMapper();
    private static final String NIFI_1_28_1_DIGEST =
            "sha256:80a0e6d255d07ab8155175448ba73d0165e8bf1837f092f835488f049a49787d";
    private static final String NIFI_2_12_0_DIGEST =
            "sha256:6f7f2840dbf178c6dd3fa13435b9b358f3be3c6fb7417de467a35a267f4d28ad";

    /** Temporary directory provided by JUnit for each test. */
    @TempDir
    private Path tempDir;

    @Test
    void testMainNifi2xProducesValidOutput() throws Exception {
        Main.main(new String[]{
            "--version", "2.12.0",
            "--image-digest", NIFI_2_12_0_DIGEST,
            "--output-dir", tempDir.toString(),
            "--timeout", "90",
            "--port", "18443"
        });

        assertOutputStructure(tempDir.toFile());
    }

    @Test
    void testMainNifi1xProducesValidOutput() throws Exception {
        Main.main(new String[]{
            "--version", "1.28.1",
            "--image-digest", NIFI_1_28_1_DIGEST,
            "--output-dir", tempDir.toString(),
            "--timeout", "90",
            "--port", "18444"
        });

        assertOutputStructure(tempDir.toFile());
    }

    @Test
    void versionMismatchLeavesPreviousExportUntouched() throws Exception {
        Path processors = Files.createDirectory(tempDir.resolve("processors"));
        Path previousExport = Files.writeString(processors.resolve("GenerateFlowFile.json"), "{}");
        var error = Assertions.assertThrows(IllegalStateException.class, () -> Main.main(new String[]{
            "--version", "2.12.0-RC1",
            "--image-digest", NIFI_2_12_0_DIGEST,
            "--output-dir", tempDir.toString(),
            "--timeout", "90",
            "--port", "18445"
        }));

        try (var output = Files.walk(tempDir)) {
            Assertions.assertAll(
                    () -> Assertions.assertEquals("NiFi reported version 2.12.0 but --version specifies 2.12.0-RC1",
                            error.getMessage()),
                    () -> Assertions.assertEquals(List.of(tempDir, processors, previousExport),
                            output.sorted().toList()),
                    () -> Assertions.assertEquals("{}", Files.readString(previousExport)));
        }
    }

    private void assertOutputStructure(File outDir) throws Exception {
        File processorsDir = new File(outDir, "processors");
        File csDir = new File(outDir, "controllerService");
        File rtDir = new File(outDir, "reportingTask");

        Assertions.assertTrue(processorsDir.isDirectory(), "processors/ directory must exist");
        Assertions.assertTrue(csDir.isDirectory(), "controllerService/ directory must exist");
        Assertions.assertTrue(rtDir.isDirectory(), "reportingTask/ directory must exist");

        Assertions.assertTrue(processorsDir.list().length > 0, "processors/ must contain at least one file");
        Assertions.assertTrue(csDir.list().length > 0, "controllerService/ must contain at least one file");
        Assertions.assertTrue(rtDir.list().length > 0, "reportingTask/ must contain at least one file");

        assertValidJsonFile(processorsDir.listFiles()[0]);
        assertValidJsonFile(csDir.listFiles()[0]);
        assertValidJsonFile(rtDir.listFiles()[0]);
    }

    private void assertValidJsonFile(File jsonFile) throws Exception {
        Assertions.assertTrue(jsonFile.getName().endsWith(".json"),
                "Output file must have .json extension: " + jsonFile.getName());

        JsonNode root = MAPPER.readTree(jsonFile);

        Assertions.assertTrue(root.has("type"), "JSON must have 'type' field in: " + jsonFile.getName());
        Assertions.assertFalse(root.get("type").asText().isEmpty(),
                "'type' must be a non-empty FQCN in: " + jsonFile.getName());

        Assertions.assertTrue(root.has("propertyDescriptors"),
                "JSON must have 'propertyDescriptors' field in: " + jsonFile.getName());
        Assertions.assertTrue(root.get("propertyDescriptors").isObject(),
                "'propertyDescriptors' must be a JSON object in: " + jsonFile.getName());
    }
}
