import Foundation

private func matchOrigin(_ url: URL, _ origin: URL) -> Bool {
    url.scheme == origin.scheme && url.host?.lowercased() == origin.host?.lowercased()
        && (url.port ?? 443) == (origin.port ?? 443)
}

private func checkOrigin(_ origin: URL) throws {
    try validateURL(origin)
    guard origin.scheme == "https", origin.query == nil, ["", "/"].contains(origin.path) else {
        throw Berth.ClientError.invalidURL
    }
}

private func expiration(_ timestamp: String?) throws -> Date {
    guard let timestamp else { throw Berth.ClientError.invalidResponse }
    let parser = ISO8601DateFormatter()
    if timestamp.contains(".") { parser.formatOptions.insert(.withFractionalSeconds) }
    guard let date = parser.date(from: timestamp), date > Date() else {
        throw Berth.ClientError.invalidResponse
    }
    return date
}

extension Berth {
    public struct Authorization: Sendable {
        public enum Outcome: String, Sendable { case ok, denied, expired, failed }
        public let url: URL
        public let expiresAt: Date
        fileprivate let installID: String
        fileprivate let returnURL: URL

        /// The callback is only a hint. Fetch the installation again to confirm its status.
        public func result(from callback: URL) throws -> Outcome {
            try validateURL(callback)
            guard var parts = URLComponents(url: callback, resolvingAgainstBaseURL: false),
                  let items = parts.queryItems, items.count == 2,
                  items.contains(URLQueryItem(name: "berth_install", value: installID)),
                  let raw = items.first(where: { $0.name == "berth_auth" })?.value,
                  let outcome = Outcome(rawValue: raw) else { throw ClientError.invalidInput }
            parts.query = nil
            guard parts.url == returnURL else { throw ClientError.invalidURL }
            guard expiresAt > Date() else { return .expired }
            return outcome
        }
    }
}

extension BerthClient {
    public func beginAuthorization(installID: String, returnURL: URL,
                                   trustedAuthorizationOrigin: URL) async throws -> Berth.Authorization {
        try checkOrigin(trustedAuthorizationOrigin)
        try validateURL(returnURL)
        guard returnURL.scheme == "https", returnURL.query == nil else { throw Berth.ClientError.invalidURL }
        let response = try await startAuthorization(.init(installId: installID, returnUrl: returnURL.absoluteString))
        guard let raw = response.authorizationUrl, let url = URL(string: raw),
              matchOrigin(url, trustedAuthorizationOrigin) else { throw Berth.ClientError.invalidURL }
        try validateURL(url)
        return try .init(url: url, expiresAt: expiration(response.expireTime), installID: installID, returnURL: returnURL)
    }
}

/// Own one host per main-frame navigation. Never forward messages from a previous document.
public actor BerthPageHost {
    public typealias Handler = @Sendable (String, String, Berth.JSONValue) async throws -> Berth.JSONValue
    private let client: BerthClient
    private let request: Berth.OpenPageRequest
    private let origin: URL
    private let bridge: URL
    private let reads: Set<String>
    private let actions: Set<String>
    private var generation = UUID()
    private var grant: Grant?
    public var expiresAt: Date? { grant?.expiresAt }

    private struct Grant {
        let url: URL
        let token: String
        let permissions: Set<String>
        let expiresAt: Date
    }

    public init(client: BerthClient, installID: String, pageID: String, trustedPageOrigin: URL,
                bridgeURL: URL, reads: Set<String> = [], actions: Set<String> = []) throws {
        try checkOrigin(trustedPageOrigin)
        try validateURL(bridgeURL)
        guard bridgeURL.scheme == "https", !matchOrigin(trustedPageOrigin, bridgeURL),
              bridgeURL.query == nil, bridgeURL.path.hasSuffix("/v1/bridge") else {
            throw Berth.ClientError.invalidURL
        }
        self.client = client
        self.request = .init(installId: installID, pageId: pageID)
        self.origin = trustedPageOrigin
        self.bridge = bridgeURL
        self.reads = reads
        self.actions = actions
    }

    public func close() {
        generation = UUID()
        grant = nil
    }

    public func open() async throws -> URL {
        close()
        let next = try await fetch()
        grant = next
        return next.url
    }

    private func fetch() async throws -> Grant {
        let current = generation
        let result = try await client.openPage(request)
        try Task.checkCancellation()
        guard current == generation else { throw CancellationError() }
        guard let raw = result.url, let url = URL(string: raw), matchOrigin(url, origin),
              result.bridgeUrl == bridge.absoluteString else { throw Berth.ClientError.invalidURL }
        try validateURL(url)
        guard let token = result.token else { throw Berth.ClientError.invalidToken }
        let expiresAt = try min(expiration(result.expireTime), bridgeExpiry(token))
        return Grant(url: url, token: token, permissions: Set(result.permissions ?? []), expiresAt: expiresAt)
    }

    // Refuse a misplaced access token before forwarding. Signature validation belongs to the bridge.
    private func bridgeExpiry(_ token: String) throws -> Date {
        struct Claims: Decodable {
            let scope, install_id, page_id: String
            let exp: Int64
        }
        let parts = token.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3, parts[0].hasPrefix("eyJ"), !parts[2].isEmpty,
              token.range(of: #"[^A-Za-z0-9._-]"#, options: .regularExpression) == nil else {
            throw Berth.ClientError.invalidToken
        }
        var payload = parts[1].replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        payload += String(repeating: "=", count: (4 - payload.count % 4) % 4)
        guard let data = Data(base64Encoded: payload), let claims = try? JSONDecoder().decode(Claims.self, from: data),
              claims.scope == "berth.bridge", claims.install_id == request.installId, claims.page_id == request.pageId,
              Double(claims.exp) > Date().timeIntervalSince1970 else { throw Berth.ClientError.invalidToken }
        return Date(timeIntervalSince1970: Double(claims.exp))
    }

    private func active(_ source: URL, _ mainFrame: Bool) throws -> Grant {
        guard mainFrame, let grant, source == grant.url, grant.expiresAt > Date() else {
            throw Berth.ClientError.invalidInput
        }
        return grant
    }

    public func renew(from source: URL, isMainFrame: Bool) async throws -> Berth.JSONValue {
        let previous = try active(source, isMainFrame)
        let next = try await fetch()
        guard next.url == previous.url, next.permissions == previous.permissions else {
            close()
            throw Berth.ClientError.invalidResponse
        }
        generation = UUID()
        grant = next
        return .object(["berth": .number(1), "event": .string("token"), "data": .object(["token": .string(next.token)])])
    }

    public func receive(_ data: Data, from source: URL, isMainFrame: Bool,
                        theme: Berth.JSONValue? = nil, context: Berth.JSONValue? = nil,
                        handler: Handler? = nil) async throws -> Berth.JSONValue? {
        let current = generation
        let page = try active(source, isMainFrame)
        guard data.count <= 65536,
              case .object(let message) = try JSONDecoder().decode(Berth.JSONValue.self, from: data),
              message["berth"] == .number(1), case .string(let method) = message["method"] else {
            throw Berth.ClientError.invalidInput
        }
        if method == "size" || method == "error" { return nil }
        guard case .number(let id) = message["id"] else { throw Berth.ClientError.invalidInput }
        var reply: [String: Berth.JSONValue] = ["berth": .number(1), "id": .number(id)]
        if method == "hello" {
            var hello: [String: Berth.JSONValue] = [
                "token": .string(page.token), "bridgeUrl": .string(bridge.absoluteString),
                "permissions": .array(page.permissions.sorted().map(Berth.JSONValue.string))
            ]
            hello["theme"] = theme
            hello["context"] = context
            reply["result"] = .object(hello)
        } else if let handler, case .object(let params) = message["params"],
                  case .string(let name) = params["name"], allows(method, name, page) {
            do {
                reply["result"] = try await handler(method, name, params["params"] ?? .null)
            } catch {
                reply["error"] = .string("failed")
            }
            try Task.checkCancellation()
            guard current == generation else { throw CancellationError() }
            _ = try active(source, isMainFrame)
        } else {
            reply["error"] = .string("denied")
        }
        return .object(reply)
    }

    private func allows(_ method: String, _ name: String, _ page: Grant) -> Bool {
        if method == "action" { return actions.contains(name) }
        guard method == "read", reads.contains(name) else { return false }
        return page.permissions.contains { permission in
            let prefix = permission.hasSuffix(":read") ? String(permission.dropLast(5)) : permission
            return permission == name || name.hasPrefix(prefix + ":")
        }
    }
}
