package dev.luminyra.berth

import kotlin.test.*
import kotlinx.coroutines.runBlocking
import okhttp3.*
import okhttp3.ResponseBody.Companion.toResponseBody

class ClientTest {
    private val base = "https://api.test/gateway"
    private fun mock(handler: (Request) -> Response) = OkHttpClient.Builder()
        .addInterceptor { handler(it.request()) }.build()

    private fun Request.reply(json: String = "{}", status: Int = 200) = Response.Builder()
        .request(this).protocol(Protocol.HTTP_1_1).code(status).message("test")
        .body(json.toResponseBody()).build()

    @Test fun rejectServiceCredentialsBeforeTransport() = runBlocking {
        val client = mock { error("Unexpected transport call") }
        for (token in listOf("sk_test", "ward_sk_test", "till_sk_test", "parley_sk_test", "berth_enroll_x", "my-app_enroll_x", "mk_bad", "a b")) {
            val http = ServiceHttp(base, { token }, client)
            assertFailsWith<IllegalArgumentException> { http.request<Unit>("GET", "/test") }
        }
    }

    @Test fun readErrorDetailsAndBackoff() = runBlocking {
        val client = mock {
            it.reply("""{"message":"slow","details":[{"reason":"LIMIT"}]}""", 429)
                .newBuilder().header("Retry-After", "10").build()
        }
        val http = ServiceHttp(base, { "user" }, client)
        val error = assertFailsWith<HttpError> { http.request<Unit>("GET", "/test") }
        assertEquals(429, error.status)
        assertEquals("LIMIT", error.code)
        assertEquals("10", error.retryAfter)
    }

    @Test fun pluginIdIsOnePathSegment() = runBlocking {
        lateinit var request: Request
        val client = BerthClient(base, { "user" }, mock { request = it; it.reply() })
        client.getPlugin(GetPluginRequest("x/y"))
        assertEquals("/gateway/v1/plugins/x%2Fy", request.url.encodedPath)
        assertNull(request.url.query)
        assertFailsWith<IllegalArgumentException> { client.getPlugin(GetPluginRequest("..")) }
        Unit
    }

    @Test fun mainFrameAndReadAllowlistGuardBridgeToken() = runBlocking {
        val client = BerthClient(base, { "ward-token" }, mock {
            it.reply("""{"url":"https://pages.test/a","token":"page-token","bridgeUrl":"https://api.test/v1/bridge","permissions":["profile"],"expireTime":"2030-01-01T00:00:00Z"}""")
        })
        val host = BerthPageHost.open(client, OpenPageRequest("i","home"), setOf("https://pages.test"),
            "https://api.test/v1/bridge", reads = mapOf("profile" to { it }, "private" to { it }), clock = { 0L })
        val hello = """{"berth":1,"id":1,"method":"hello"}"""
        assertNull(host.receive(host.url, false, hello))
        assertNull(host.receive(host.url + "x", true, hello))
        val response = host.receive(host.url, true, hello).toString()
        assertTrue("page-token" in response)
        assertFalse("ward-token" in response)
        val read = """{"berth":1,"id":2,"method":"read","params":{"name":"profile","params":"ok"}}"""
        assertTrue("ok" in host.receive(host.url, true, read).toString())
        assertTrue("error" in host.receive(host.url, true, read.replace("profile","private")).toString())
        assertNull(host.renewIfDue())
        assertFailsWith<IllegalArgumentException> {
            BerthPageHost.open(client, OpenPageRequest("i","home"), setOf("https://other.test"), "https://api.test/v1/bridge")
        }
        Unit
    }

    @Test fun renewalPinsPageAndPermissions() = runBlocking {
        var now = 0L
        var requests = 0
        val client = BerthClient(base, { "ward-token" }, mock {
            requests++
            val expiry = if (requests == 1) 10 else 20
            val page = if (requests > 2) "other" else "a"
            it.reply("""{"url":"https://pages.test/$page","token":"t$requests","bridgeUrl":"https://api.test/b","expireTime":"1970-01-01T00:00:${expiry}Z"}""")
        })
        val host = BerthPageHost.open(client, OpenPageRequest("i","home"), setOf("https://pages.test"),
            "https://api.test/b", clock = { now })
        now = 10_000L
        assertTrue("error" in host.receive(host.url, true, """{"berth":1,"id":1,"method":"hello"}""").toString())
        assertTrue("t2" in host.renewIfDue(1000).toString())
        assertNull(host.renewIfDue(1000))
        now = 19_500L
        assertFailsWith<IllegalStateException> { host.renewIfDue(1000) }
        Unit
    }

    @Test fun oauthRejectsUnexpectedProvider() = runBlocking {
        val client = BerthClient(base, { "user" }, mock {
            it.reply("""{"authorizationUrl":"https://evil.test/auth","expireTime":"2100-01-01T00:00:00Z"}""")
        })
        assertFailsWith<IllegalArgumentException> {
            client.authorizationLink("i", "https://app.test/result", setOf("https://oauth.test"))
        }
        Unit
    }
}
