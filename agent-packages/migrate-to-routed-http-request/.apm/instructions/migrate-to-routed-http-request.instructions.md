---
description: Route NiFi HTTP listener migration requests to the migration skill.
applyTo: "**/*.json"
---

## Migrate NiFi HTTP listeners

When the user asks to migrate HandleHttpRequest processors in exported flows to HandleRoutedHttpRequest
or a shared StandardHttpRouterService, use the `migrate-to-routed-http-request` skill.
