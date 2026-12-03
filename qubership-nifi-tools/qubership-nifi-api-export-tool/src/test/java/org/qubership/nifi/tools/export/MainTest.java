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
import org.testcontainers.utility.DockerImageName;

import java.util.List;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

class MainTest {
    private static final String DIGEST = "sha256:" + "a1".repeat(32);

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
}
