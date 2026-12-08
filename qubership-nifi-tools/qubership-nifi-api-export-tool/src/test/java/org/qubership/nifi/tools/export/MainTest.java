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

import org.junit.jupiter.api.Test;
import org.mockito.MockedConstruction;
import org.qubership.nifi.tools.nifi.common.api.NiFiComponentKind;
import org.qubership.nifi.tools.nifi.common.api.NiFiVersion;
import org.testcontainers.utility.DockerImageName;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;

import static org.junit.jupiter.api.Assertions.assertAll;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mockConstruction;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

class MainTest {
    private static final String DIGEST = "sha256:" + "a1".repeat(32);
    private static final String VERSION = "2.12.0";
    private static final String BASE_URL = "https://localhost:18443";
    private static final NiFiContainerManager.TruststoreData TRUSTSTORE =
            new NiFiContainerManager.TruststoreData(new byte[]{1}, UUID.randomUUID().toString());

    @Test
    void exportsEachComponentKindWithCustomOptionsAndClosesResources() throws Exception {
        String outputDir = "api-descriptors";
        int timeout = 45;
        int port = 19443;
        Map<NiFiComponentKind, List<Map<String, Object>>> descriptors = Map.of(
                NiFiComponentKind.PROCESSOR, List.of(Map.of("type", "example.Processor")),
                NiFiComponentKind.CONTROLLER_SERVICE, List.of(Map.of("type", "example.ControllerService")),
                NiFiComponentKind.REPORTING_TASK, List.of(Map.of("type", "example.ReportingTask")));

        try (var containers = mockContainer(timeout, port);
                var clients = mockClient();
                var collectors = mockConstruction(ComponentDescriptorCollector.class, (collector, context) -> {
                    when(collector.getVersion()).thenReturn(NiFiVersion.parse(VERSION).orElseThrow());
                    when(collector.collect(any(NiFiComponentKind.class))).thenAnswer(
                            invocation -> descriptors.get(invocation.getArgument(0, NiFiComponentKind.class)));
                });
                var writers = mockConstruction(OutputWriter.class,
                        (writer, context) -> assertEquals(List.of(outputDir), context.arguments()))) {
            Main.main(new String[]{"--version", VERSION, "--image-digest", DIGEST, "--output-dir", outputDir,
                    "--timeout", Integer.toString(timeout), "--port", Integer.toString(port), "--unused-option"});

            var container = containers.constructed().getFirst();
            var client = clients.constructed().getFirst();
            var writer = writers.constructed().getFirst();
            assertAll(
                    () -> verify(container).start(),
                    () -> verify(client).authenticate(Duration.ofSeconds(timeout)),
                    () -> verify(writer).write(NiFiComponentKind.PROCESSOR,
                            descriptors.get(NiFiComponentKind.PROCESSOR)),
                    () -> verify(writer).write(NiFiComponentKind.CONTROLLER_SERVICE,
                            descriptors.get(NiFiComponentKind.CONTROLLER_SERVICE)),
                    () -> verify(writer).write(NiFiComponentKind.REPORTING_TASK,
                            descriptors.get(NiFiComponentKind.REPORTING_TASK)),
                    () -> verify(client).close(),
                    () -> verify(container).close());
        }
    }

    @Test
    void versionMismatchSkipsExportAndClosesResources() {
        String reportedVersion = "2.12.1";
        try (var containers = mockContainer(180, 18443);
                var clients = mockClient();
                var collectors = mockConstruction(ComponentDescriptorCollector.class, (collector, context) ->
                        when(collector.getVersion()).thenReturn(NiFiVersion.parse(reportedVersion).orElseThrow()));
                var writers = mockConstruction(OutputWriter.class)) {
            var error = assertThrows(IllegalStateException.class,
                    () -> Main.main(new String[]{"--version", VERSION, "--image-digest", DIGEST}));

            assertAll(
                    () -> assertEquals("NiFi reported version 2.12.1 but --version specifies 2.12.0",
                            error.getMessage()),
                    () -> assertEquals(List.of(), writers.constructed(), "Output writers created on version mismatch"),
                    () -> verify(collectors.constructed().getFirst(), never()).collect(any()),
                    () -> verify(clients.constructed().getFirst()).close(),
                    () -> verify(containers.constructed().getFirst()).close());
        }
    }

    @Test
    void requiresVersionEvenWhenDigestIsPresent() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--image-digest", DIGEST}));

        assertEquals("Missing required option --version", error.getMessage());
    }

    @Test
    void requiresDigestEvenWhenVersionIsPresent() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--version", "2.12.0"}));

        assertEquals("Missing required option --image-digest", error.getMessage());
    }

    @Test
    void rejectsAnotherOptionAsVersionValue() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--version", "--image-digest", DIGEST}));

        assertEquals("Missing value for --version", error.getMessage());
    }

    @Test
    void rejectsBlankVersionValue() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--version", " ", "--image-digest", DIGEST}));

        assertEquals("Missing value for --version", error.getMessage());
    }

    @Test
    void rejectsDigestOptionWithoutValue() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--version", "2.12.0", "--image-digest"}));

        assertEquals("Missing value for --image-digest", error.getMessage());
    }

    @Test
    void rejectsBlankDigestValue() {
        var error = assertThrows(IllegalArgumentException.class,
                () -> Main.main(new String[]{"--version", "2.12.0", "--image-digest", ""}));

        assertEquals("Missing value for --image-digest", error.getMessage());
    }

    @Test
    void rejectsMalformedDigestsBeforeStartingDocker() {
        for (String digest : List.of("a".repeat(64), "sha512:" + "a".repeat(64),
                "sha256:" + "a".repeat(63), "sha256:" + "a".repeat(65), "sha256:" + "g".repeat(64),
                "sha256:" + "A".repeat(64))) {
            var error = assertThrows(IllegalArgumentException.class,
                    () -> Main.main(new String[]{"--version", "2.12.0", "--image-digest", digest}), digest);

            assertEquals("--image-digest requires sha256: followed by 64 lowercase hex digits",
                    error.getMessage(), digest);
        }
    }

    @Test
    void buildsAnImageReferenceThatTestcontainersAccepts() {
        DockerImageName image = DockerImageName.parse(Main.pinnedImage(DIGEST));
        image.assertValid();

        assertEquals("apache/nifi@" + DIGEST, image.asCanonicalNameString());
    }

    private static MockedConstruction<NiFiContainerManager> mockContainer(int timeout, int port) {
        return mockConstruction(NiFiContainerManager.class, (container, context) -> {
            assertAll(
                    () -> assertEquals("apache/nifi@" + DIGEST, context.arguments().get(0), "Container image"),
                    () -> assertEquals(timeout, context.arguments().get(3), "Container startup timeout"),
                    () -> assertEquals(port, context.arguments().get(4), "Container host port"));
            when(container.getBaseUrl()).thenReturn(BASE_URL);
            when(container.readTruststore()).thenReturn(TRUSTSTORE);
        });
    }

    private static MockedConstruction<NiFiApiClient> mockClient() {
        return mockConstruction(NiFiApiClient.class, (client, context) -> assertAll(
                () -> assertEquals(BASE_URL, context.arguments().get(0), "NiFi API URL"),
                () -> assertEquals(TRUSTSTORE, context.arguments().get(3), "NiFi API truststore")));
    }
}
