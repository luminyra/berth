package dev.luminyra.berth

import io.ktor.http.URLProtocol
import kotlin.concurrent.Volatile
import kotlin.time.Clock
import kotlin.time.Instant
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.*

/** An HTTPS address the way browsers write it: a lowercase host, no default port and always a path. */
private fun secure(value: String): String {
    val url = endpoint(value)
    require(url.protocol == URLProtocol.HTTPS) { "Expected an HTTPS address" }
    val port = if (url.port == url.protocol.defaultPort) "" else ":${url.port}"
    val rest = value.substringAfter("://").dropWhile { it != '/' && it != '?' }
    return "https://${url.host}$port${if (rest.startsWith("/")) rest else "/$rest"}"
}

/** The part of a [secure] address up to its path, with the first slash. */
private fun origin(address: String) = address.substring(0, address.indexOf('/', "https://".length) + 1)
private fun now() = Clock.System.now().toEpochMilliseconds()
private fun expiry(value: String?) = Instant.parse(requireNotNull(value)).toEpochMilliseconds()

/** The app supplies a fixed HTTPS App Link and allowed identity-provider origins. */
suspend fun BerthClient.authorizationLink(
    installId: String, returnUrl: String, allowedOrigins: Set<String>,
): StartAuthorizationResponse {
    require('?' !in secure(returnUrl) && allowedOrigins.isNotEmpty())
    val reply = startAuthorization(StartAuthorizationRequest(installId, returnUrl))
    val origin = origin(secure(requireNotNull(reply.authorizationUrl)))
    require(allowedOrigins.any { secure(it) == origin })
    check(expiry(reply.expireTime) > now())
    return reply
}

typealias PageHandler = suspend (JsonElement) -> JsonElement

/** One instance per main-frame document. Never use a URL supplied in the message as its source. */
class BerthPageHost private constructor(
    private val client: BerthClient,
    private val request: OpenPageRequest,
    val url: String,
    private val bridge: String,
    private val permissions: Set<String>,
    private val reads: Map<String, PageHandler>,
    private val actions: Map<String, PageHandler>,
    private val clock: () -> Long,
    initial: OpenPageResponse,
) {
    private val lock = Mutex()
    @Volatile private var grant = initial
    val expiresAtMs: Long get() = expiry(grant.expireTime)

    companion object {
        suspend fun open(
            client: BerthClient,
            request: OpenPageRequest,
            pageOrigins: Set<String>,
            bridgeUrl: String,
            reads: Map<String, PageHandler> = emptyMap(),
            actions: Map<String, PageHandler> = emptyMap(),
            clock: () -> Long = ::now,
        ): BerthPageHost {
            val initial = client.openPage(request)
            val url = secure(requireNotNull(initial.url))
            require(pageOrigins.any { secure(it) == origin(url) })
            val bridge = secure(bridgeUrl)
            require('?' !in bridge && secure(requireNotNull(initial.bridgeUrl)) == bridge)
            check(!initial.token.isNullOrBlank() && expiry(initial.expireTime) > clock())
            return BerthPageHost(client, request, url, bridge, initial.permissions.orEmpty().toSet(),
                reads.toMap(), actions.toMap(), clock, initial)
        }
    }

    /** Send the returned event to this document only. A changed grant requires reopening the page. */
    suspend fun renewIfDue(leadMs: Long = 30_000): JsonObject? = lock.withLock {
        require(leadMs >= 0)
        if (expiresAtMs - clock() > leadMs) return@withLock null
        val fresh = client.openPage(request)
        check(secure(requireNotNull(fresh.url)) == url && secure(requireNotNull(fresh.bridgeUrl)) == bridge)
        check(fresh.permissions.orEmpty().toSet() == permissions && !fresh.token.isNullOrBlank())
        check(expiry(fresh.expireTime) > clock())
        grant = fresh
        buildJsonObject {
            put("berth", 1)
            put("event", "token")
            putJsonObject("data") { put("token", fresh.token) }
        }
    }

    suspend fun receive(
        sourceUrl: String,
        isMainFrame: Boolean,
        message: String,
        context: JsonElement = JsonNull,
        theme: JsonObject = JsonObject(emptyMap()),
        visible: Boolean = true,
        notice: (String, JsonObject) -> Unit = { _, _ -> },
    ): JsonObject? {
        if (!isMainFrame || sourceUrl != url || message.length > 65_536) return null
        val input = try { codec.parseToJsonElement(message) as? JsonObject }
            catch (_: IllegalArgumentException) { null } ?: return null
        if (input["berth"] != JsonPrimitive(1)) return null
        val method = (input["method"] as? JsonPrimitive)?.content ?: return null
        val params = input["params"] as? JsonObject ?: JsonObject(emptyMap())
        val id = input["id"]
        if (id == null) {
            if (method == "size" || method == "error") notice(method, params)
            return null
        }
        if (id !is JsonPrimitive || id.isString || id.longOrNull == null) return null
        fun reply(key: String, value: JsonElement) = buildJsonObject {
            put("berth", 1)
            put("id", id)
            put(key, value)
        }
        fun deny() = reply("error", JsonPrimitive("Request denied"))
        val active = grant
        if (expiry(active.expireTime) <= clock()) return deny()
        if (method == "hello") return reply("result", buildJsonObject {
            put("token", active.token)
            put("bridge_url", bridge)
            put("permissions", JsonArray(permissions.map { JsonPrimitive(it) }))
            put("context", context)
            put("theme", theme)
            put("visible", visible)
        })
        val name = (params["name"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return deny()
        val handler = when (method) {
            "read" -> if (name in permissions) reads[name] else null
            "action" -> actions[name]
            else -> null
        } ?: return deny()
        return try { reply("result", handler(params["params"] ?: JsonNull)) }
        catch (cancel: CancellationException) { throw cancel }
        catch (_: Exception) { deny() }
    }
}
