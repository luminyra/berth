package dev.luminyra.berth

import kotlin.test.*
import kotlinx.coroutines.runBlocking

class ClientTest {
    private val base = "https://api.test/gateway"

    @Test fun rejectServiceCredentialsBeforeTransport() = runBlocking {
        val client = mock { error("Unexpected transport call") }
        for (token in listOf("sk_test", "ward_sk_test", "till_sk_test", "parley_sk_test", "berth_enroll_x", "my-app_enroll_x", "mk_bad", "a b")) {
            val http = ServiceHttp(base, { token }, client)
            assertFailsWith<IllegalArgumentException> { http.request<Unit>("GET", "/test") }
        }
    }

    @Test fun readErrorDetailsAndBackoff() = runBlocking {
        val client = mock {
            Reply("""{"message":"slow","details":[{"reason":"LIMIT"}]}""", 429, "Retry-After" to "10")
        }
        val http = ServiceHttp(base, { "user" }, client)
        val error = assertFailsWith<HttpError> { http.request<Unit>("GET", "/test") }
        assertEquals(429, error.status)
        assertEquals("LIMIT", error.code)
        assertEquals("10", error.retryAfter)
    }

    @Test fun pluginIdIsOnePathSegment() = runBlocking {
        lateinit var request: Sent
        val client = BerthClient(base, { "user" }, mock { request = it; Reply() })
        client.getPlugin(GetPluginRequest("x/y"))
        assertEquals("/gateway/v1/plugins/x%2Fy", request.url.encodedPath)
        assertEquals("", request.url.encodedQuery)
        assertFailsWith<IllegalArgumentException> { client.getPlugin(GetPluginRequest("..")) }
        Unit
    }

    @Test fun mainFrameAndReadAllowlistGuardBridgeToken() = runBlocking {
        val client = BerthClient(base, { "ward-token" }, mock {
            Reply("""{"url":"https://pages.test/a","token":"page-token","bridgeUrl":"https://api.test/v1/bridge","permissions":["profile"],"expireTime":"2030-01-01T00:00:00Z"}""")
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
            Reply("""{"url":"https://pages.test/$page","token":"t$requests","bridgeUrl":"https://api.test/b","expireTime":"1970-01-01T00:00:${expiry}Z"}""")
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
            Reply("""{"authorizationUrl":"https://evil.test/auth","expireTime":"2100-01-01T00:00:00Z"}""")
        })
        assertFailsWith<IllegalArgumentException> {
            client.authorizationLink("i", "https://app.test/result", setOf("https://oauth.test"))
        }
        Unit
    }

    @Test fun addressesReadAsBrowsersWriteThem() = runBlocking {
        suspend fun page(url: String, vararg origins: String) =
            BerthPageHost.open(BerthClient(base, { "user" }, mock {
                Reply("""{"url":"$url","token":"t","bridgeUrl":"https://API.test:443/b","expireTime":"2100-01-01T00:00:00Z"}""")
            }), OpenPageRequest("i", "home"), setOf(*origins), "https://api.test/b").url
        assertEquals("https://pages.test/a?x=1&y", page("https://Pages.test:443/a?x=1&y", "https://pages.test"))
        assertEquals("https://pages.test/?x=%2F", page("https://pages.test?x=%2F", "https://PAGES.test/"))
        assertEquals("https://pages.test:8443/", page("https://pages.test:8443", "https://pages.test:8443"))
        for (origin in listOf("https://pages.test", "https://pages.test:8443/a", "http://pages.test:8443")) {
            assertFailsWith<IllegalArgumentException> { page("https://pages.test:8443", origin) }
        }
        assertFailsWith<IllegalArgumentException> { page("https://pages.test@evil.test/", "https://pages.test") }
        Unit
    }
}
