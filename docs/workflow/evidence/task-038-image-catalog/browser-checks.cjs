const h = require("./browser-harness.cjs");
const { assert, fs, path, out, sleep, models } = h;
const checks = [];
const named = (page, name) => page.getByRole("button", { name, exact: true });
const label = name => new RegExp(name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));

async function until(condition, message, timeout = 7000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    if (await condition()) return;
    await sleep(80);
  }
  throw new Error(message);
}

async function switchBinding(f, id) {
  await f.page.evaluate(async key => {
    const api = await import("/src/lib/api.ts");
    const { binding } = await api.bindSub2APIKey(key);
    window.dispatchEvent(new CustomEvent(api.SUB2API_BINDING_CHANGED_EVENT, { detail: binding }));
  }, id);
  assert.equal(f.data.active, id);
}

async function ready(f, route) {
  const { page } = f;
  await f.open(route);
  if (route === "/image-arena") {
    await until(async () => (await page.getByText("智能体 1", { exact: true }).count()) > 0 ||
      (await named(page, "多智能体").count()) > 0, "Arena did not initialize");
    if (!await page.getByText("智能体 1", { exact: true }).count()) await named(page, "多智能体").click();
    if (await named(page, "生图").count()) await named(page, "生图").click();
  }
  if (route === "/ecommerce-suite") {
    if (f.data.active === "b") await page.getByRole("button", { name: /主图快生成/ }).last().click();
    else await named(page, "空白项目").click();
  }
  if (route === "/game-promo") await page.getByRole("heading", { name: "游戏推广套图" }).waitFor();
  await until(() => f.data.catalog.some(entry => entry.status !== "pending"), `No catalog response for ${route}`);
}

function trigger(page, route, name) {
  if (route === "/image") return page.getByRole("button", { name: /选择模型，当前/ }).last();
  if (route === "/game-promo") return page.getByLabel("支持参考图的图片模型");
  if (route === "/ecommerce-suite" || route === "/social") {
    const caption = route === "/social" ? "配图模型" : "图片模型";
    return page.locator("label").filter({ has: page.getByText(caption, { exact: true }) }).getByRole("combobox");
  }
  return page.getByRole("combobox").filter({ hasText: label(name) }).first();
}

async function inspectOptions(page, route, model) {
  const selector = trigger(page, route, model.name);
  if (route === "/game-promo") {
    const rows = await selector.locator("option").evaluateAll(options => options.filter(option => !option.disabled).map(option => option.value));
    assert.deepEqual(rows, [model.id]);
    return rows;
  }
  await selector.click({ timeout: 5000 });
  let rows;
  if (route === "/image") {
    const menu = selector.locator("..").locator("button");
    rows = (await menu.allTextContents()).slice(1);
    assert.equal(rows.length, 1);
    assert.match(rows[0], label(model.name));
    await selector.click();
  } else {
    const options = page.getByRole("option");
    await options.first().waitFor({ timeout: 5000 });
    rows = await options.allTextContents();
    assert.equal(rows.length, 1);
    assert.match(rows[0], label(model.name));
    await page.keyboard.press("Escape");
  }
  return rows;
}

function imagePosts(data) {
  return data.post.filter(event => /image-(generations|edits)|\/v1\/images|generate-cards/.test(event.routePath));
}

async function verifyDisabled(locator) {
  await locator.waitFor({ timeout: 4000 });
  assert.equal(await locator.isDisabled(), true);
}

async function preparePromo(page) {
  await page.getByLabel("推广标题").fill("QA 星球探险");
  await page.getByLabel("短卖点").fill("探索未知世界");
  for (const index of [1, 2, 3, 4, 5]) {
    await page.getByLabel(`轮播${index}主题`).fill(`主题${index}`);
    await page.getByLabel(`轮播${index}文案`).fill(`测试文案${index}`);
  }
  await named(page, "确认文案").click();
  await named(page, "文案已确认").waitFor();
}

function withFixture(browser, base, name, route, initial, operation) {
  return (async () => {
    const f = await h.fixture(browser, base, initial);
    try {
      await ready(f, route);
      const detail = await operation(f);
      assert.deepEqual(f.data.errors, []);
      checks.push({ name, status: "PASS", detail, catalog: f.data.catalog, imagePosts: imagePosts(f.data), blockedExternalHosts: [...new Set(f.data.externalBlocked)] });
      console.log(`PASS ${name}`);
    } catch (error) {
      checks.push({ name, status: "FAIL", error: error.message, url: new URL(f.page.url()).pathname, catalog: f.data.catalog,
        imagePosts: imagePosts(f.data), browserErrors: f.data.errors });
      console.error(`FAIL ${name}: ${error.message}`);
      await f.page.screenshot({ path: path.join(out, `failure-${name}.png`), timeout: 3000 }).catch(() => {});
    } finally {
      await f.context.close();
    }
  })();
}

const routeName = { "/image": "image", "/image-arena": "arena", "/canvas": "canvas", "/ecommerce-suite": "ecommerce", "/social": "social", "/game-promo": "promo" };

async function main(browser, base) {
  for (const route of h.routes) {
    await withFixture(browser, base, `menu-${routeName[route]}`, route, "a", async f => inspectOptions(f.page, route, models.a));
  }
  await withFixture(browser, base, "empty-and-error-retry", "/image", "empty", async f => {
    const { page, data } = f;
    await page.getByRole("button", { name: "刷新模型" }).waitFor();
    const prompt = page.locator("textarea:visible").last();
    await prompt.fill("QA fixture prompt survives binding changes");
    await verifyDisabled(named(page, "生成图片"));
    await switchBinding(f, "error");
    const retry = page.getByRole("button", { name: "重试", exact: true });
    await retry.waitFor();
    assert.ok(data.catalog.some(entry => entry.key === "error" && entry.status === "503"));
    await verifyDisabled(named(page, "生成图片"));
    await retry.click();
    await inspectOptions(page, "/image", models.a);
    assert.equal(await prompt.inputValue(), "QA fixture prompt survives binding changes");
    assert.deepEqual(imagePosts(data), []);
    await named(page, "生成图片").click();
    await until(() => imagePosts(data).length === 1, "No positive-control image submission");
    assert.equal(imagePosts(data)[0].model, models.a.id);
    return { empty: "submit disabled", error: "submit disabled", retry: "draft preserved; current advertised model submitted" };
  });
  await withFixture(browser, base, "late-binding-and-stale-promo", "/game-promo", "a", async f => {
    const { page, data } = f;
    await preparePromo(page);
    const selector = trigger(page, "/game-promo");
    await selector.selectOption(models.a.id);
    assert.equal(await named(page, "生成主图").isEnabled(), true);
    const hold = { entered: h.deferred(), release: h.deferred(), finished: h.deferred() };
    data.holdNext = hold;
    try {
      await switchBinding(f, "a");
      await Promise.race([hold.entered.promise, sleep(5000).then(() => { throw new Error("Old binding request never entered"); })]);
      await verifyDisabled(named(page, "生成主图"));
      await switchBinding(f, "b");
      await until(() => data.catalog.some(entry => entry.key === "b" && entry.status === "200"), "New binding response not seen");
      await until(async () => await selector.locator(`option[value="${models.b.id}"]`).count() === 1, "New binding never displayed");
    } finally {
      hold.release.resolve();
    }
    await Promise.race([hold.finished.promise, sleep(5000).then(() => { throw new Error("Old release did not settle"); })]);
    await assert.rejects(selector.selectOption(models.a.id, { timeout: 500 }));
    await verifyDisabled(named(page, "生成主图"));
    assert.equal(await page.getByLabel("推广标题").inputValue(), "QA 星球探险");
    await inspectOptions(page, "/game-promo", models.b);
    assert.deepEqual(imagePosts(data), []);
    await selector.selectOption(models.b.id);
    await named(page, "生成主图").click();
    await until(() => imagePosts(data).length === 1, "No promo positive control");
    assert.equal(imagePosts(data)[0].model, models.b.id);
    return { lateResult: data.catalog.find(entry => entry.key === "a" && entry !== data.catalog[0])?.status,
      loadingBlocked: true, savedModelBlocked: true, draftPreserved: true };
  });
  for (const route of ["/canvas", "/ecommerce-suite"]) {
    await withFixture(browser, base, `professional-${routeName[route]}`, route, "b", async f => {
      const { page, data } = f;
      const production = named(page, "生产模式").first();
      if (route === "/canvas") await page.getByPlaceholder(/补充提示词/).first().fill("QA fixture canvas prompt");
      await production.click();
      const submit = route === "/ecommerce-suite" ? named(page, "生成生产素材") : named(page, "图片生成").last();
      await until(() => submit.isEnabled(), "Professional submit must be eligible before binding switch");
      await switchBinding(f, "a");
      await until(() => data.catalog.some(entry => entry.key === "a" && entry.status === "200"), "Replacement binding never resolved");
      await verifyDisabled(named(page, route === "/canvas" ? "生产模式不可用" : "生产模式").first());
      if (route === "/ecommerce-suite") await verifyDisabled(named(page, "生成生产素材"));
      else {
        await verifyDisabled(named(page, "图片生成").last());
        assert.equal(await page.getByPlaceholder(/补充提示词/).first().inputValue(), "QA fixture canvas prompt");
        await named(page, "切回普通模式").click();
        await until(() => submit.isEnabled(), "Canvas regular mode did not recover with advertised model");
      }
      assert.deepEqual(imagePosts(data), []);
      return { lockedModel: models.b.id, replacement: models.a.id, noImagePost: true };
    });
  }
  await withFixture(browser, base, "persisted-identifiers", "/game-promo", "a", async f => {
    const expected = ["auto", "qa-renderer-custom", "qa-renderer-legacy"];
    const actual = await f.page.evaluate(async ids => {
      const store = await import("/src/store/image-conversations.ts");
      const now = new Date().toISOString();
      const make = (id, model, status) => ({ id, title: id, createdAt: now, updatedAt: now, turns: [{
        id: `turn-${id}`, prompt: "fixture", model, mode: "generate", referenceImages: [], count: 1,
        size: "auto", images: [], createdAt: now, status,
      }] });
      const legacy = { id: "qa-legacy", title: "Legacy", createdAt: now, updatedAt: now,
        prompt: "fixture", model: ids[2], mode: "generate", images: [] };
      await store.saveImageConversations([make("qa-auto", ids[0], "success"), make("qa-custom", ids[1], "queued"), legacy]);
      const read = await store.listImageConversations();
      return ["qa-auto", "qa-custom", "qa-legacy"].map(id => read.find(row => row.id === id)?.turns[0]?.model);
    }, expected);
    assert.deepEqual(actual, expected);
    return actual;
  });
  await withFixture(browser, base, "restored-queue-unavailable-model", "/game-promo", "a", async f => {
    const { page, data } = f;
    await page.evaluate(async () => {
      const store = await import("/src/store/image-conversations.ts");
      const now = new Date().toISOString();
      await store.saveImageConversation({ id: "qa-queue", title: "QA restored image queue", createdAt: now, updatedAt: now, turns: [{
        id: "qa-queued-turn", prompt: "QA unavailable model task", model: "qa-renderer-custom", mode: "generate",
        referenceImages: [], count: 1, size: "auto",
        images: [{ id: "qa-queued-image", taskId: "qa-stale-server-task", status: "loading", taskStatus: "queued" }],
        createdAt: now, status: "queued",
      }] });
      localStorage.setItem(store.ACTIVE_IMAGE_CONVERSATION_STORAGE_KEY, "qa-queue");
    });
    await f.open("/image");
    await until(() => data.polls.length > 0, "Restored task was not checked for existing server work");
    await page.getByText("当前生图模型不可用，请选择可用模型后重试", { exact: false }).first().waitFor({ timeout: 8000 });
    assert.deepEqual(imagePosts(data), []);
    return { recoveredStatusReads: [...new Set(data.polls)], noNewImagePost: true };
  });
}

fs.mkdirSync(out, { recursive: true });
h.run(main).catch(error => checks.push({ status: "FAIL", name: "harness", error: error.stack })).finally(() => {
  fs.writeFileSync(path.join(out, "browser-results.json"), `${JSON.stringify({ checks }, null, 2)}\n`);
  if (checks.some(check => check.status !== "PASS")) process.exitCode = 1;
});
