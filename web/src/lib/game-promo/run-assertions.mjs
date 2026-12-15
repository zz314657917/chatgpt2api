import { createServer } from "vite";
const server = await createServer({ server: { middlewareMode: true }, appType: "custom" });
try {
  await server.ssrLoadModule("/src/lib/game-promo/core.assert.ts");
  const { runPromoBatchAssertions } = await server.ssrLoadModule("/src/lib/game-promo/batch.test.ts");
  const batch = runPromoBatchAssertions();
  console.log(`${batch.status}: ${batch.checks} game-promo batch assertions`);
  const { runPromoApplicationAssertions } = await server.ssrLoadModule("/src/lib/game-promo/application.test.ts");
  console.log(`PASS: ${runPromoApplicationAssertions().checks} game-promo application assertions`);
} finally {
  await server.close();
}
