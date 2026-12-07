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

import org.qubership.nifi.tools.nifi.common.api.NiFiComponentKind;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.regex.Pattern;

/**
 * CLI entry point. Parses arguments, starts NiFi in TestContainers, collects component descriptors,
 * and writes JSON output.
 */
public final class Main {

    private static final Logger LOG = LoggerFactory.getLogger(Main.class);

    private static final Pattern SHA256_DIGEST = Pattern.compile("sha256:[0-9a-f]{64}");
    private static final String DEFAULT_OUTPUT_DIR = "./nifi-api-output";
    private static final int DEFAULT_TIMEOUT = 180;
    private static final int DEFAULT_PORT = 18443;

    private Main() { }

    /**
     * Exports component descriptors from a pinned NiFi image after checking the reported version.
     *
     * @param args required {@code --version} and {@code --image-digest} options and optional
     *             {@code --output-dir}, {@code --timeout}, and {@code --port} options, each followed by its value
     * @throws IllegalArgumentException if a required option or its value is missing, or the digest is malformed
     * @throws IllegalStateException if the reported NiFi version differs from {@code --version}
     * @throws Exception if any step of the export process fails
     */
    public static void main(final String[] args) throws Exception {
        String nifiVersion = null;
        String imageDigest = null;
        String outputDir = DEFAULT_OUTPUT_DIR;
        String username = "admin";
        String password = UUID.randomUUID().toString();
        int timeout = DEFAULT_TIMEOUT;
        int port = DEFAULT_PORT;

        for (int i = 0; i < args.length; i++) {
            switch (args[i]) {
                case "--version":
                    nifiVersion = requiredValue(args, ++i);
                    break;
                case "--image-digest":
                    imageDigest = requiredValue(args, ++i);
                    break;
                case "--output-dir":
                    outputDir = args[++i];
                    break;
                case "--timeout":
                    timeout = Integer.parseInt(args[++i]);
                    break;
                case "--port":
                    port = Integer.parseInt(args[++i]);
                    break;
                default:
                    // ignore unknown flags
                    break;
            }
        }

        if (nifiVersion == null) {
            throw new IllegalArgumentException("Missing required option --version");
        }
        String nifiImage = pinnedImage(imageDigest);

        LOG.info("Starting NiFi API diff tool");
        LOG.info("  version    : {}", nifiVersion);
        LOG.info("  output-dir : {}", outputDir);
        LOG.info("  username   : {}", username);
        LOG.info("  timeout    : {}s", timeout);
        LOG.info("  port       : {}", port);

        try (NiFiContainerManager containerManager =
                new NiFiContainerManager(nifiImage, username, password, timeout, port)) {
            containerManager.start();
            String baseUrl = containerManager.getBaseUrl();
            NiFiContainerManager.TruststoreData truststoreData = containerManager.readTruststore();
            try (NiFiApiClient apiClient = new NiFiApiClient(baseUrl, username, password, truststoreData)) {
                apiClient.authenticate(Duration.ofSeconds(timeout));

                ComponentDescriptorCollector collector = new ComponentDescriptorCollector(apiClient);
                String reportedVersion = collector.getVersion().getRaw();
                if (!nifiVersion.equals(reportedVersion)) {
                    throw new IllegalStateException("NiFi reported version %s but --version specifies %s"
                            .formatted(reportedVersion, nifiVersion));
                }
                OutputWriter writer = new OutputWriter(outputDir);

                for (NiFiComponentKind kind : NiFiComponentKind.values()) {
                    LOG.info("Collecting {} descriptors...", kind);
                    List<Map<String, Object>> components = collector.collect(kind);
                    LOG.info("  found {} components for {}", components.size(), kind);
                    writer.write(kind, components);
                }

                LOG.info("Done. Output written to: {}", outputDir);
            }
        }
    }

    private static String requiredValue(final String[] args, final int valueIndex) {
        if (valueIndex == args.length || args[valueIndex].isBlank() || args[valueIndex].startsWith("--")) {
            throw new IllegalArgumentException("Missing value for " + args[valueIndex - 1]);
        }
        return args[valueIndex];
    }

    static String pinnedImage(final String imageDigest) {
        if (imageDigest == null) {
            throw new IllegalArgumentException("Missing required option --image-digest");
        }
        if (!SHA256_DIGEST.matcher(imageDigest).matches()) {
            throw new IllegalArgumentException("--image-digest requires sha256: followed by 64 lowercase hex digits");
        }
        return "apache/nifi@" + imageDigest;
    }
}
