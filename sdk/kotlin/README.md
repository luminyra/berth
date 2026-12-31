# Berth for Kotlin, Android and iOS

Browse plugins and manage personal installs, credentials, authorization, approvals, tools and pages.

## Local integration

This Kotlin Multiplatform library runs on the JVM, Android 8 (API 26) or newer, and iOS on arm64 devices and simulators. It is built with JDK 17, Kotlin 2.5.0, Ktor 3.6.3 and Android Gradle Plugin 9.5.3, so the build needs the Android SDK, also for a JVM app. Add the build in `settings.gradle.kts`, adjusting the path to your checkout.

```kotlin
includeBuild("../berth/sdk/kotlin") { name = "luminyra-berth" }
```

Keep the name, which tells the SDKs of different services apart. In the module's `build.gradle.kts`, use the local dependency with Google's Maven repository and Maven Central enabled. In a multiplatform module it belongs to `commonMain`.

```kotlin
dependencies {
    implementation("dev.luminyra:luminyra-berth:local")
}
```

An Android app needs compile SDK 37 or newer. If its root project already selects Kotlin 2.5.0, keep that setting. Otherwise, the `apply false` declaration updates the Kotlin compiler used by Android Gradle Plugin 9.5.3 so it can read the SDK's metadata.

```kotlin
plugins {
    id("com.android.application") version "9.5.3"
    kotlin("jvm") version "2.5.0" apply false
}

android {
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig { minSdk = 26 }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}
```

Android apps need `android.permission.INTERNET`. Use the HTTPS endpoint for your deployment. Cleartext is allowed only on loopback. The suspending token provider supplies the current user access token without a Bearer prefix. Never embed service keys in an app.

```kotlin
import dev.luminyra.berth.*

suspend fun example(endpoint: String, token: suspend () -> String?): ListPluginsResponse {
    val client = BerthClient(endpoint, token)
    return client.listPlugins()
}
```

For a selected plugin use `installPlugin` and `listInstalls`. Review requested permissions before calling `decideApproval`. Handle authorization URLs through the platform browser and keep credentials out of logs.

Coroutine cancellation cancels the underlying HTTP call. Catch `HttpError` for service failures and inspect `status`, `code` and `retryAfter`. Other network failures throw `kotlinx.io.IOException`, which is `java.io.IOException` on the JVM and Android. Avoid logging tokens, response details or request bodies. The SDK disables redirects and automatic connection retries. A request takes at most 30 seconds, plus the wait of a long poll. Requests go through OkHttp on the JVM and Android and through URLSession on iOS. You can pass a Ktor `HttpClient` of your own, without the `HttpCookies` and `HttpRedirect` plugins. If it has `HttpTimeout`, its limits apply instead.

## Contract

The generated [BerthClient and models](src/commonMain/kotlin/dev/luminyra/berth/BerthClient.kt) follow ProtoJSON. Pass 64-bit integers as decimal strings. An enumeration keeps a value that this version does not know, so give every `when` an `else` branch. Review user permissions before changing the [RPC list](../../sdk/contract/rpc.json). After editing that list or the [service definitions](../../api/proto/), regenerate from the repository root. One [generator](../typescript/tool/generate.mjs) writes all three clients.

```sh
cd sdk/typescript
npm ci
npm run generate
```

Gradle uses the checked-in sources directly and does not require Node.js.

## Trusted page host and authorization

```kotlin
val host = BerthPageHost.open(
    client, OpenPageRequest(installId, pageId),
    setOf("https://pages.example.org"), "https://api.example.org/v1/bridge",
    reads = mapOf("profile" to { _ -> publicProfileJson() }),
)
val reply = host.receive(currentDocumentUrl, isMainFrame, message)
val event = host.renewIfDue() // Check periodically before host.expiresAtMs.
```

Use a dedicated WebView for `host.url`. Pin the message channel to the expected origin, check the native main-frame flag and URL, and invalidate the host on navigation or logout. Only send a reply or token event to the same document after rechecking these conditions. Never inject untrusted message text as JavaScript. Avoid exposing a global JavaScript interface to all frames.

The host handles `hello`, declared and locally allowed reads, explicitly supplied actions, and optional size/error notices. Validate handler arguments and keep context and results safe for the plugin. Expired grants fail closed. Renewal checks the page URL, bridge URL and permission set. Reopen on a grant change. Never log bridge messages, tokens or authorization links.

For provider sign-in call `client.authorizationLink(installId, fixedHttpsAppLink, allowedProviderOrigins)` and launch the URL in an external browser. Validate the verified App Link path and returned install ID, then re-read the server's install status. The app chooses the return link and provider allowlist from trusted configuration.

## Tests

From the Luminyra workspace root run `tug dev run -C berth/sdk/kotlin -- gradle test`. Tests use a simulated transport and require no credentials. On a Mac, `gradle iosSimulatorArm64Test` runs them on an iOS simulator, and `-Pios.simulator=<name>` on one that has already started.
