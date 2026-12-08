const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const net = require("node:net");
const { spawn } = require("node:child_process");
const { once } = require("node:events");

const root = process.env.QA_SOURCE_ROOT || path.resolve(__dirname, "../../../..");
const out = process.env.QA_OUT_DIR || __dirname;
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const routes = ["/image", "/image-arena", "/canvas", "/ecommerce-suite", "/social", "/game-promo"];
const model = (id, name, enabled = true, kind = "image") => ({
  id, name, kind, enabled, capabilities: [kind === "text" ? "chat" : kind],
});
const models = {
  a: model("gpt-image-2", "QA Image A"),
  b: model("gpt-image-2-official", "QA Image B"),
  disabled: model("gpt-image-2.5-flare", "QA Disabled", false),
  chat: model("auto", "QA Text", true, "text"),
};
const bindings = Object.fromEntries(["a", "b", "empty", "error"].map(key => [key, {
  owner_id: "fixture-owner", sub2api_user_id: "fixture-user", api_key_id: key,
  api_key_name: `QA Channel ${key.toUpperCase()}`, group_id: `fixture-${key}`,
  group_name: `QA Group ${key.toUpperCase()}`, has_bound_api_key: true,
}]));
const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jcVwAAAAASUVORK5CYII=", "base64");

function playwright() {
  for (const modulePath of ["playwright", path.join(process.env.APPDATA || "", "npm/node_modules/playwright")]) {
    try { return require(modulePath); } catch (error) {
      if (error.code !== "MODULE_NOT_FOUND") throw error;
    }
  }
  throw new Error("Installed Playwright runtime unavailable");
}

async function startVite() {
  const server = net.createServer();
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const port = server.address().port;
  await new Promise(resolve => server.close(resolve));
  const entry = path.join(root, "web/node_modules/vite/bin/vite.js");
  assert.ok(fs.existsSync(entry), "Vite dependencies must already be installed");
  const base = `http://127.0.0.1:${port}`;
  const child = spawn(process.execPath, [entry, "--host", "127.0.0.1", "--port", port, "--strictPort"], {
    cwd: path.join(root, "web"), windowsHide: true, stdio: ["ignore", "pipe", "pipe"],
    env: { ...process.env, VITE_API_URL: base },
  });
  const log = [];
  child.stdout.on("data", chunk => log.push(String(chunk)));
  child.stderr.on("data", chunk => log.push(String(chunk)));
  const stop = async () => {
    if (child.exitCode !== null || child.signalCode !== null) return;
    const exited = once(child, "exit");
    child.kill();
    await exited;
  };
  for (let attempt = 0; attempt < 100; attempt++) {
    try { if ((await fetch(base)).ok) return { base, stop }; } catch {}
    if (child.exitCode !== null) break;
    await sleep(150);
  }
  await stop();
  throw new Error(`Vite startup failed: ${log.join("")}`);
}

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

async function fixture(browser, base, initial = "a") {
  const context = await browser.newContext({ viewport: { width: 1440, height: 980 }, serviceWorkers: "block" });
  const social = { id: "qa-social-project", platform: "xhs", status: "copy_ready", topic: "QA social draft",
    cards: [{ id: "qa-card", index: 0, title: "QA card", visual_mode: "ai", image_prompt: "Fixture image" }],
  };
  const data = {
    active: initial, post: [], catalog: [], unknown: [], externalBlocked: [],
    errors: [], tasks: new Map(), polls: [], holdNext: null, transient: 1, socialProjects: [social],
  };
  const session = {
    key: "qa-fixture-only", role: "user", subjectId: "fixture-user", provider: "sub2api",
    creationConcurrentLimit: 20, creationRpmLimit: 60,
    menuPaths: ["/image", "/canvas", "/ecommerce-suite", "/social", "/profile"],
    apiPermissions: [], menus: [], sub2api: bindings[initial],
  };
  await context.addInitScript(initialSession => {
    if (!sessionStorage.getItem("chatgpt2api_auth_session:tab"))
      sessionStorage.setItem("chatgpt2api_auth_session:tab", JSON.stringify(initialSession));
    localStorage.setItem("smart-canvas-onboarding-dismissed-v1", "1");
  }, session);
  await context.route("**/*", async route => {
    const request = route.request(), url = new URL(request.url()), routePath = url.pathname;
    const method = request.method();
    const reply = (body, status = 200) => route.fulfill({ status, json: body });
    if (url.origin !== base) {
      data.externalBlocked.push(url.hostname);
      return route.abort("blockedbyclient");
    }
    if (routePath === "/auth/session" || routePath === "/api/profile") return reply({
      ok: true, version: "qa", role: session.role, subject_id: session.subjectId, name: "QA Fixture",
      provider: "sub2api", sub2api: bindings[data.active], menu_paths: session.menuPaths,
      creation_concurrent_limit: 20, creation_rpm_limit: 60, api_permissions: [], menus: [],
    });
    if (routePath === "/api/sub2api/binding") {
      if (method === "POST" || method === "PUT") {
        const next = request.postDataJSON().api_key_id;
        assert.ok(bindings[next], "Binding must remain inside fixture");
        data.active = next;
      }
      return reply({ binding: bindings[data.active] });
    }
    if (routePath === "/api/sub2api/api-keys") return reply({ binding: bindings[data.active],
      items: Object.entries(bindings).map(([id, binding]) => ({
        id, name: binding.api_key_name, group_id: binding.group_id, group_name: binding.group_name,
        supports_image_generation: true,
      })),
    });
    if (routePath === "/api/canvas/models") {
      const key = data.active;
      const event = { key, status: "pending" };
      data.catalog.push(event);
      const hold = data.holdNext;
      if (hold) {
        data.holdNext = null;
        hold.entered.resolve();
        await hold.release.promise;
      }
      try {
        if (key === "error" && data.transient-- > 0) {
          await reply({ error: { message: "QA transient catalog failure" } }, 503);
          event.status = "503";
        } else {
          const items = key === "empty" ? [models.chat] : [models.chat, key === "b" ? models.b : models.a, models.disabled];
          await reply({ items });
          event.status = "200";
        }
      } catch {
        event.status = "cancelled";
      } finally {
        hold?.finished.resolve();
      }
      return;
    }
    if (routePath === "/api/teams") return reply({ scope: { type: "personal" }, teams: [] });
    if (routePath === "/api/canvases") return reply({ items: [] });
    if (routePath === "/api/social-projects" && method === "GET") return reply({ items: data.socialProjects });
    if (routePath === `/api/social-projects/${social.id}`) return reply({ item: social });
    if (routePath === "/api/images" || routePath === "/api/image-collections" || routePath === "/api/managed-text-assets")
      return reply({ items: [], groups: [], has_more: false, next_cursor: "" });
    if (/^\/(?:images|image-thumbnails|image-previews)\//.test(routePath)) return route.fulfill({ contentType: "image/png", body: png });
    if (routePath === "/api/creation-tasks" && method === "GET") {
      const ids = (url.searchParams.get("ids") || "").split(",");
      data.polls.push(...ids.filter(Boolean));
      return reply({ items: ids.map(id => data.tasks.get(id)).filter(Boolean), missing_ids: [] });
    }
    if (/^\/(?:api|auth|v1|admin)(?:\/|$)/.test(routePath) || !["GET", "HEAD"].includes(method)) {
      if (method !== "GET" && method !== "HEAD") {
        let body;
        try { body = request.postDataJSON(); } catch {
          body = Object.fromEntries([...(request.postData() || "").matchAll(/name="([^"]+)"\r\n\r\n([^\r\n]*)/g)].map(match => [match[1], match[2]]));
        }
        const record = { method, routePath, model: body?.model ?? body?.image_model, key: data.active };
        data.post.push(record);
        if (/^\/api\/creation-tasks\/image-(?:generations|edits)$/.test(routePath)) {
          const task = {
            id: body.client_task_id, mode: routePath.endsWith("edits") ? "edit" : "generate",
            model: record.model, status: "running", data: [], created_at: new Date().toISOString(),
          };
          data.tasks.set(task.id, task);
          return reply(task);
        }
      }
      data.unknown.push({ method, routePath });
      return reply({ items: [] });
    }
    return route.continue();
  });
  const page = await context.newPage();
  page.on("pageerror", error => data.errors.push(error.message));
  async function open(route) {
    await page.goto(`${base}${route}`, { waitUntil: "domcontentloaded" });
    await page.locator("main").first().waitFor();
  }
  return { context, page, data, open };
}

async function run(fn) {
  const app = await startVite();
  let browser;
  try {
    browser = await playwright().chromium.launch({ headless: true,
      executablePath: process.env.QA_CHROME || "C:/Program Files/Google/Chrome/Application/chrome.exe" });
    return await fn(browser, app.base);
  } finally {
    try { await browser?.close(); } finally { await app.stop(); }
  }
}

module.exports = { assert, fs, path, out, sleep, routes, models, fixture, deferred, run };
