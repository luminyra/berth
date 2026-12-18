// berth's bridge for plugin pages. A page loads it beside its own files,
// as <script src="_berth/bridge.js"></script>, or, written for magpie, as
// <script src="_magpie/bridge.js"></script>: both are this script.
//
// The page talks to the app that shows it (the host) and, for its
// plugin's own tools and options, to berth with a short-lived bridge token
// that the host hands it. Messages to the host are JSON objects:
//
//   page -> host  {berth: 1, id, method, params}
//   host -> page  {berth: 1, id, result} | {berth: 1, id, error: "message"}
//                 {berth: 1, event: "theme" | "visibility" | "token" | "action", data}
//
// They travel by window.BerthHost.postMessage(json string) where the host
// put a BerthHost channel (a Flutter webview's JavaScriptChannel), and the
// host answers by calling window.berthReceive(object); else by
// parent.postMessage(object, "*") to the frame's parent, which answers
// with postMessage to the frame.
//
// Methods the host answers: hello (the token and theme), read (one of the
// reads the plugin declared), action (an app action), size and error
// (notices, no answer needed).
//
// The page's API, window.berth, and window.magpie for magpie's pages:
//
//   await berth.ready             the theme, once the host answered hello
//   berth.theme                   { dark, lang, tokens: { bg, fg, ... } }
//   berth.onTheme(fn)             fn(theme) on each change
//   await berth.options.get()     the install's options
//   await berth.options.set(o)    replaces them, and answers with them
//   await berth.read(name, p)     a read the plugin's manifest declares
//   await berth.tools.call(n, a)  one of its plugin's tools, as its user:
//                                 { text, isError, structured, result }
//   await berth.action(name, p)   an app action, which the host answers
//   berth.context                 what the host said of where the page is
//   berth.visible, berth.onVisibility(fn), berth.onAction(fn)
(() => {
  const waiting = new Map();
  let next = 0;
  const themed = [];
  const watched = [];
  let acting = null;
  const acted = [];
  let token = "";
  let bridgeURL = "";
  let permissions = null;

  const host = globalThis.BerthHost && typeof globalThis.BerthHost.postMessage === "function" ? globalThis.BerthHost : null;
  function send(msg) {
    if (host) host.postMessage(JSON.stringify(msg));
    else parent.postMessage(msg, "*");
  }
  function call(method, params) {
    const id = ++next;
    return new Promise((resolve, reject) => {
      waiting.set(id, { resolve, reject });
      send({ berth: 1, id, method, params });
    });
  }
  function receive(m) {
    if (typeof m === "string") {
      try { m = JSON.parse(m); } catch { return; }
    }
    if (!m || (m.berth !== 1 && m.magpie !== 1)) return;
    if (m.event === "theme") {
      api.theme = m.data;
      paint(m.data);
      for (const fn of themed) { try { fn(m.data); } catch (err) { report(err); } }
      return;
    }
    if (m.event === "token") {
      token = String(m.data?.token || "");
      return;
    }
    if (m.event === "visibility") {
      api.visible = !!m.data?.visible;
      for (const fn of watched) { try { fn(api.visible); } catch (err) { report(err); } }
      return;
    }
    if (m.event === "action") {
      if (acting) act(m.data); else acted.push(m.data);
      return;
    }
    const w = waiting.get(m.id);
    if (!w) return;
    waiting.delete(m.id);
    if (m.error) w.reject(new Error(m.error)); else w.resolve(m.result);
  }
  globalThis.berthReceive = receive;
  if (!host) {
    addEventListener("message", (e) => {
      if (e.source !== parent) return;
      receive(e.data);
    });
  }

  function paint(theme) {
    if (!theme) return;
    const root = document.documentElement;
    root.dataset.theme = theme.dark ? "dark" : "light";
    root.style.colorScheme = theme.dark ? "dark" : "light only";
    root.lang = theme.lang || "en";
    for (const [k, v] of Object.entries(theme.tokens || {})) {
      root.style.setProperty("--berth-" + k, v);
      root.style.setProperty("--magpie-" + k, v);
    }
  }
  function report(err) {
    send({ berth: 1, method: "error", params: { message: String(err?.message || err) } });
  }
  addEventListener("error", (e) => report(e.error || e.message));
  addEventListener("unhandledrejection", (e) => report(e.reason));
  function act(data) {
    try { Promise.resolve(acting(data)).catch(report); } catch (err) { report(err); }
  }

  // berth: the bridge's own API, with the token the host handed over.
  async function berth(method, path, body) {
    await api.ready;
    if (!token || !bridgeURL) throw new Error("the host gave the page no bridge token");
    const r = await fetch(bridgeURL + path, {
      method,
      headers: { authorization: "Bearer " + token, ...(body ? { "content-type": "application/json" } : {}) },
      body: body ? JSON.stringify(body) : undefined,
      credentials: "omit",
      cache: "no-store",
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) {
      // an RFC 9457 problem: detail is the message, details[].reason the
      // BERTH_ code, such as BERTH_NEEDS_APPROVAL
      const reason = (Array.isArray(data?.details) && data.details.find((d) => d && d.reason)?.reason) || "";
      throw Object.assign(new Error(data?.detail || r.statusText), { code: reason, status: r.status });
    }
    return data;
  }

  const api = {
    theme: null,
    context: {},
    visible: true,
    onTheme(fn) { themed.push(fn); },
    onVisibility(fn) { watched.push(fn); },
    onAction(fn) {
      acting = fn;
      for (const d of acted.splice(0)) act(d);
    },
    options: {
      get: () => berth("GET", "/options").then((o) => o.values || {}),
      set: (options) => berth("PUT", "/options", { values: options || {} }).then((o) => o.values || {}),
    },
    read(name, params) {
      if (permissions && !permissions.some((p) => p === name || name.startsWith(p.replace(/:read$/, "") + ":"))) {
        return Promise.reject(new Error(`the plugin declared no read ${name}`));
      }
      return call("read", { name, params });
    },
    tools: {
      call: (name, args) =>
        berth("POST", "/tools/" + encodeURIComponent(name) + ":call", { tool: name, arguments: args || {} }).then((r) => ({
          text: r.text || "",
          isError: !!r.isError,
          structured: r.structured,
          result: r.resultJson ? JSON.parse(r.resultJson) : undefined,
        })),
    },
    action: (name, params) => call("action", { name, params }),
  };
  api.ready = call("hello").then((h) => {
    h = h || {};
    token = String(h.token || "");
    bridgeURL = String(h.bridge_url || h.bridgeUrl || "").replace(/\/$/, "");
    permissions = Array.isArray(h.permissions) ? h.permissions : null;
    api.context = h.context || {};
    if (h.visible === false) api.visible = false;
    api.theme = h.theme || { dark: false, lang: navigator.language, tokens: {} };
    paint(api.theme);
    return api.theme;
  });

  let told = -1;
  const size = () => {
    const height = Math.ceil(document.documentElement.getBoundingClientRect().height);
    if (height === told) return;
    told = height;
    send({ berth: 1, method: "size", params: { height } });
  };
  const watch = () => {
    if (typeof ResizeObserver === "function") new ResizeObserver(size).observe(document.documentElement);
    size();
  };
  if (document.readyState === "loading") addEventListener("DOMContentLoaded", watch); else watch();

  window.berth = api;
  window.magpie = api;
})();
