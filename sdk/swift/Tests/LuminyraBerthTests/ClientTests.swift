import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import Testing
import LuminyraBerth

private let base = URL(string: "https://gateway.test/api/")!

@Test func requestBinding() async throws {
    let client = try BerthClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.httpMethod == "GET")
        #expect(request.url?.absoluteString == base.absoluteString + "v1/plugins/x%2Fy")
        #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer user")
        #expect(request.httpBody == nil)
        return (Data(#"{}"#.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    _ = try await client.getPlugin(.init(pluginId: "x/y"))
}

@Test func rejectsUnsafeCredentials() async throws {
    #expect(throws: Berth.ClientError.self) {
        _ = try BerthClient(baseURL: URL(string: "http://example.test/")!, accessToken: { nil })
    }
    for token in ["", "sk_x", "till_sk_x", "ward_sk_x", "parley_sk_x", "berth_enroll_x", "my-app_enroll_x", "Bearer bad", "x\r\ny"] {
        let client = try BerthClient(baseURL: base, accessToken: { token }, transport: { _ in
            Issue.record("Unexpected network call")
            throw CancellationError()
        })
        await #expect(throws: Berth.ClientError.self) {
            _ = try await client.getPlugin(.init(pluginId: "x/y"))
        }
    }
}

@Test func errorDetails() async throws {
    let client = try BerthClient(baseURL: base, accessToken: { "user" }, transport: { _ in
        let response = HTTPURLResponse(url: base, statusCode: 429, httpVersion: nil, headerFields: ["Retry-After": "7"])!
        return (Data(#"{"details":[{"reason":"RATE_LIMITED"}]}"#.utf8), response)
    })
    do {
        _ = try await client.getPlugin(.init(pluginId: "x/y"))
        Issue.record("Expected HTTP error")
    } catch let error as Berth.HTTPError {
        #expect(error.code == "RATE_LIMITED")
        #expect(error.status == 429)
        #expect(error.retryAfter == "7")
    }
}

private let pages = URL(string: "https://pages.test/")!
private let bridge = base.appendingPathComponent("v1/bridge")

private func pageHost(scope: String = "berth.bridge", expiry: String = "2099-01-01T00:00:00.123Z",
                      page: String = "https://pages.test/index.html") throws -> BerthPageHost {
    let claims = #"{"scope":"\#(scope)","install_id":"i","page_id":"p","exp":4070908800}"#
    let payload = Data(claims.utf8).base64EncodedString().replacingOccurrences(of: "=", with: "")
        .replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_")
    let client = try BerthClient(baseURL: base, accessToken: { "user" }, transport: { _ in
        let response = Berth.OpenPageResponse(url: page, token: "eyJ0eXAiOiJKV1QifQ.\(payload).test",
            bridgeUrl: bridge.absoluteString, expireTime: expiry, permissions: ["notes:read"])
        return (try JSONEncoder().encode(response), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    return try BerthPageHost(client: client, installID: "i", pageID: "p", trustedPageOrigin: pages,
                             bridgeURL: bridge, reads: ["notes:list", "private:list"])
}

@Test func helloAndRenewalAreMainFrameOnly() async throws {
    let host = try pageHost()
    let url = try await host.open()
    let hello = Data(#"{"berth":1,"method":"hello","id":1}"#.utf8)
    await #expect(throws: Berth.ClientError.self) {
        _ = try await host.receive(hello, from: url, isMainFrame: false)
    }
    await #expect(throws: Berth.ClientError.self) {
        _ = try await host.receive(hello, from: pages, isMainFrame: true)
    }
    guard case .object(let reply) = try await host.receive(hello, from: url, isMainFrame: true),
          case .object(let value) = reply["result"], case .string(let token) = value["token"] else {
        Issue.record("Missing grant")
        return
    }
    #expect(token.hasPrefix("eyJ"))
    #expect(value["bridgeUrl"] == .string(bridge.absoluteString))
    let event = try await host.renew(from: url, isMainFrame: true)
    #expect(event == .object(["berth": .number(1), "event": .string("token"), "data": .object(["token": .string(token)])]))
    await host.close()
    await #expect(throws: Berth.ClientError.self) {
        _ = try await host.receive(hello, from: url, isMainFrame: true)
    }
}

@Test func onlyDeclaredAndAllowlistedReadsRun() async throws {
    let host = try pageHost()
    let url = try await host.open()
    for name in ["notes:list", "private:list", "notes:delete"] {
        let data = Data(#"{"berth":1,"method":"read","id":2,"params":{"name":"\#(name)"}}"#.utf8)
        let response = try await host.receive(data, from: url, isMainFrame: true) { method, key, _ in
            #expect(method == "read")
            #expect(key == "notes:list")
            return .bool(true)
        }
        if name == "notes:list" {
            #expect(response == .object(["berth": .number(1), "id": .number(2), "result": .bool(true)]))
        } else {
            #expect(response == .object(["berth": .number(1), "id": .number(2), "error": .string("denied")]))
        }
    }
}

@Test func refusesInvalidPageGrant() async throws {
    for host in try [pageHost(scope: "user"), pageHost(expiry: "2001-01-01T00:00:00Z"),
                     pageHost(page: "https://rogue.test/index.html")] {
        await #expect(throws: Berth.ClientError.self) { _ = try await host.open() }
    }
}

@Test func authorizationIsBoundToInstallAndCallback() async throws {
    let client = try BerthClient(baseURL: base, accessToken: { "user" }, transport: { _ in
        let json = #"{"authorizationUrl":"https://auth.test/login","expireTime":"2099-01-01T00:00:00Z"}"#
        return (Data(json.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    let auth = try await client.beginAuthorization(installID: "i", returnURL: base,
        trustedAuthorizationOrigin: URL(string: "https://auth.test")!)
    let query = "?berth_install=i&berth_auth=ok"
    #expect(try auth.result(from: URL(string: base.absoluteString + query)!) == .ok)
    for invalid in ["https://evil.test/api/" + query, base.absoluteString + query + "&berth_auth=ok",
                    base.absoluteString + "?berth_install=other&berth_auth=ok"] {
        #expect(throws: Berth.ClientError.self) { _ = try auth.result(from: URL(string: invalid)!) }
    }
}
