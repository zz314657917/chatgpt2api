const { assert, fs, path, fixture, run, sleep } = require("../task-038-image-catalog/browser-harness.cjs");
const { createHash } = require("node:crypto");
const { deflateSync, inflateRawSync } = require("node:zlib");

const slots = [
  ["好友动态",160,90,"hero"],["通用界面",160,90,"hero"],["首页-轮播图",1082,300,"banner"],
  ["首页-排行榜",96,54,"hero"],["首页-好友动态",140,160,"portrait-short"],["首页-近期推荐",140,160,"portrait-short"],
  ["新品推荐",140,180,"portrait-long"],["游戏列表",140,160,"portrait-short"],["详情页-轮播图",400,225,"hero"],
  ["详情页-同类游戏",140,180,"portrait-long"],["咨询首页-推荐游戏",240,135,"hero"],
  ...Array.from({length:5},(_,i)=>[`轮播图${i+1}`,400,225,`carousel-${i+1}`]),
];
const ids = [...new Set(slots.map(x=>x[3]))];
const names = { hero:"主视觉", banner:"首页横幅", "portrait-short":"短竖版","portrait-long":"长竖版",
  ...Object.fromEntries(Array.from({length:5},(_,i)=>[`carousel-${i+1}`,`轮播图${i+1}`])) };
const out = __dirname;
const sourcePaths = ["web/src/app/game-promo","web/src/lib/game-promo","web/src/store/game-promo-projects.ts"];
const result = { scenarios: [], downloads: [], isolation: [], source: { before: manifest() } };
const sha = bytes => createHash("sha256").update(bytes).digest("hex");
function manifest() {
  const root = path.resolve(__dirname,"../../../..");
  const files = sourcePaths.flatMap(p=>fs.statSync(path.join(root,p)).isDirectory()
    ? fs.readdirSync(path.join(root,p),{recursive:true}).map(i=>path.join(p,i)).filter(i=>fs.statSync(path.join(root,i)).isFile()) : [p]);
  return Object.fromEntries(files.sort().map(p=>[p.replaceAll("\\","/"),createHash("sha256").update(fs.readFileSync(path.join(root,p))).digest("hex")]));
}
function crc32(data) {
  let c = -1;
  for (const b of data) {
    c ^= b;
    for(let i=0;i<8;i++) c = (c>>>1) ^ ((c&1) ? 0xedb88320 : 0);
  }
  return (c ^ -1) >>> 0;
}
function u32(n) { const b=Buffer.alloc(4); b.writeUInt32BE(n); return b; }
const signature=Buffer.from("89504e470d0a1a0a","hex");
function png(rgb) {
  const w=64,h=48;
  function chunk(name, data) {
    const payload=Buffer.concat([Buffer.from(name),data]);
    return Buffer.concat([u32(data.length),payload,u32(crc32(payload))]);
  }
  const rows=Buffer.alloc((w*3+1)*h);
  for(let y=0;y<h;y++) for(let x=0;x<w;x++) {
    const color=x<16 ? [255,255,255] : x>=48 ? [0,0,0] : rgb;
    rows.set(color,y*(w*3+1)+1+x*3);
  }
  return Buffer.concat([signature,chunk("IHDR",Buffer.concat([u32(w),u32(h),Buffer.from([8,2,0,0,0])])),
    chunk("IDAT",deflateSync(rows)),chunk("IEND",Buffer.alloc(0))]);
}
const seedColor = id => [40+ids.indexOf(id)*19,75,163];
const freshColor = id => [36,65+ids.indexOf(id)*19,133];
const appColor = [190,42,147];
const seedDraft={title:"海岛探险",sellingPoint:"探索岛屿并建造家园",carousel:Array.from({length:5},(_,i)=>({theme:`海岛主题${i+1}`,copy:`海岛文案${i+1}`}))};
const projectName="海岛周年档", gameName="浮岛物语", renamed="海岛周年档新标签", oldID="fixture-campaign-old";
const newCopy5="新活动船帆主题";

async function waitFor(fn, desc, ms=12000) {
  const stop=Date.now()+ms;
  let last;
  while(Date.now()<stop) { try { const value=await fn(); if(value) return value; } catch(e) { last=e; } await sleep(120); }
  throw new Error(`Timed out: ${desc}${last ? `; ${last.message}` : ""}`);
}
async function pngData(page, bytes) {
  assert.deepEqual(bytes.subarray(0,8),signature);
  return page.evaluate(async(b64)=>{
    const img=new Image(); img.src=`data:image/png;base64,${b64}`; await img.decode();
    const canvas=document.createElement("canvas"); canvas.width=img.width; canvas.height=img.height;
    const draw=canvas.getContext("2d"); draw.drawImage(img,0,0);
    return {width:img.width,height:img.height,pixel:Array.from(draw.getImageData(Math.floor(img.width/2),Math.floor(img.height/2),1,1).data)};
  },bytes.toString("base64"));
}
function zipEntries(b) {
  const entries=new Map(); let p=0;
  while(b.readUInt32LE(p)===0x04034b50) {
    const mode=b.readUInt16LE(p+8), size=b.readUInt32LE(p+18), flags=b.readUInt16LE(p+6);
    assert.equal(flags&8,0);
    const key=b.toString("utf8",p+30,p+30+b.readUInt16LE(p+26));
    const start=p+30+b.readUInt16LE(p+26)+b.readUInt16LE(p+28);
    const compressed=b.subarray(start,start+size);
    const bytes=mode===0 ? compressed : mode===8 ? inflateRawSync(compressed) : assert.fail(`ZIP mode ${mode}`);
    assert.equal(crc32(bytes),b.readUInt32LE(p+14));
    assert.equal(entries.has(key),false);
    entries.set(key,bytes);
    p=start+size;
  }
  assert.equal(b.readUInt32LE(p),0x02014b50);
  assert.equal(b.readUInt32LE(b.length-22),0x06054b50);
  assert.equal(b.readUInt16LE(b.length-12),entries.size);
  return entries;
}
function postedFields(request) {
  try { return request.postDataJSON(); } catch {}
  const boundary=/boundary="?([^";]+)"?/i.exec(request.headers()["content-type"])[1];
  const raw=request.postDataBuffer().toString("latin1");
  return Object.fromEntries(raw.split(`--${boundary}`).slice(1,-1).flatMap(part=>{
    const sep=part.indexOf("\r\n\r\n"), disposition=part.slice(0,sep);
    const field=/\bname="([^"]+)"/i.exec(disposition)?.[1];
    return !field || /\bfilename=/.test(disposition) ? [] : [[field,Buffer.from(part.slice(sep+4,-2),"latin1").toString("utf8")]];
  }));
}
async function promoFixture(browser, base, completed=true) {
  const fx=await fixture(browser,base), { context, page, data }=fx;
  const posts=[], probes=[], images=new Map(ids.map(id=>[`/images/seed-${id}.png`,png(seedColor(id))]));
  images.set("/images/fixture-ref.png",png([81,151,95]));
  const missing=new Set();
  const tasks=new Map();
  const fixtureGuard=[];
  let subjectId="fixture-user";
  await context.route("**/*",async route=>{
    const req=route.request(), url=new URL(req.url()), pathname=url.pathname, method=req.method();
    if(url.origin!==base) return route.fallback(); // Base fixture aborts all foreign origins.
    const reply=(json,status=200)=>route.fulfill({status,json});
    if (pathname==="/qa-blank") return route.fulfill({status:200,contentType:"text/html",body:"<!doctype html><title>QA fixture seed</title>"});
    if(method==="GET" && pathname==="/api/sub2api/balance") return reply({balance:0,available:0});
    if(method==="GET" && pathname==="/auth/providers") return reply({linuxdo:{enabled:false},sub2api:{enabled:true},registration:{enabled:false}});
    if(method==="GET" && subjectId!=="fixture-user" && (pathname==="/auth/session" || pathname==="/api/profile")) return reply({
      ok:true,version:"qa",role:"user",subject_id:subjectId,provider:"sub2api",name:"QA second fixture",
      sub2api:{owner_id:"fixture-owner",sub2api_user_id:subjectId,api_key_id:"a",api_key_name:"QA Channel A",
        group_id:"fixture-a",group_name:"QA Group A",has_bound_api_key:true},
      menu_paths:["/image","/profile"],creation_concurrent_limit:20,creation_rpm_limit:60,api_permissions:[],menus:[],
    });
    if (images.has(pathname)) return route.fulfill({contentType:"image/png",body:images.get(pathname)});
    if (/^\/(?:images|image-thumbnails|image-previews|image-references)\//.test(pathname)) {
      fixtureGuard.push({ method,pathname }); return reply({error:"unknown fixture image"},404);
    }
    if(pathname==="/api/creation-tasks" && method==="GET") {
      const queried=(url.searchParams.get("ids")||"").split(",").filter(Boolean);
      probes.push(...queried);
      return reply({items:queried.map(id=>tasks.get(id)).filter(Boolean),missing_ids:queried.filter(id=>!tasks.has(id))});
    }
    if (method==="POST" && /^\/api\/creation-tasks\/image-(?:generations|edits)$/.test(pathname)) {
      const fields=postedFields(req);
      const design=ids.find(id=>fields.prompt?.includes(`完整的${names[id]}推广海报`));
      const id=fields.client_task_id;
      if(!design || !id || tasks.has(id)) {
        fixtureGuard.push({ method,pathname,design,id, prompt: fields.prompt });
        return reply({error:"unexpected fixture task"},400);
      }
      const asset=`/images/mock-${design}-${posts.length+1}.png`;
      images.set(asset,png(freshColor(design)));
      const job={id, model:fields.model, mode:pathname.endsWith("edits")?"edit":"generate", status:"success",
        data:[{local_url:asset}],created_at:new Date().toISOString(),updated_at:new Date().toISOString()};
      tasks.set(id,job);
      posts.push({ design,id, model:fields.model, mode:job.mode, prompt:fields.prompt });
      return reply({...job,status:"running",data:[]});
    }
    if (/^\/(?:api|auth|v1|admin)(?:\/|$)/.test(pathname)) return route.fallback(); // Base fixture never sends API to Vite.
    if (["GET","HEAD"].includes(method) && (/^\/(?:src|node_modules|@vite|@react-refresh|@id|@fs|fonts|assets)(?:\/|$)/.test(pathname)
       || /\.(?:js|css|svg|png|webp|ico|woff2?|ttf)$/.test(pathname) || pathname==="/game-promo")) return route.continue();
    missing.add(`${method} ${pathname}`);
    return route.abort("blockedbyclient");
  });
  await page.goto(`${base}/qa-blank`);
  try {
    await page.evaluate(async ({ seedDraft, completed, ids, gameName, projectName, oldID })=>{
      // The blank fixture intentionally lacks Vite's client module, which defines this global in dev.
      window.__APP_VERSION__="0.0.0-fixture";
      const s=await import("/src/store/game-promo-projects.ts");
      const scope=await s.capturePromoScope();
      const p={...s.newPromoProject(),id:oldID,title:gameName,projectName,
        facts:"探索岛屿与建造家园",activity:"周年预热",draft:seedDraft,copyConfirmed:true,
        references:[{ id:"fixture-ref",source:"/images/fixture-ref.png",name:"海岛参考.png",purpose:"保留主角特征" }]};
      // Deliberately seed an existing pre-migration project without version signatures.
      if(completed) for(const id of ids) {
        const v={id:`seed-${id}`,createdAt:new Date().toISOString(),status:"success",source:`/images/seed-${id}.png`,prompt:`Fixture ${id}`};
        p.versions[id]=[v]; p.selected[id]=v.id;
        if(id==="hero") p.heroApproved=v.id;
      }
      await s.mutatePromoProjects(scope,()=>({items:[p],result:null}));
    },{seedDraft,completed,ids,gameName,projectName,oldID});
  } catch (error) {
    await context.close();
    throw error;
  }
  return { ...fx, posts, probes, fixtureGuard, missing, context, page, data,
    switchMockAccount: async(next)=>{
      subjectId=next;
      await page.evaluate(next=> {
        const key="chatgpt2api_auth_session:tab";
        const current=JSON.parse(sessionStorage.getItem(key));
        current.subjectId=next; current.sub2api.sub2api_user_id=next;
        sessionStorage.setItem(key,JSON.stringify(current));
      },next);
      await page.reload();
    },
    close: async()=>{ result.isolation.push({ submitted:posts, polls:probes, unexpectedFixture:fixtureGuard, unknownAPI:data.unknown,
      blockedForeign:data.externalBlocked, unmatchedLocal:[...missing], pageErrors:data.errors, unexpectedPosts:data.post });
      await context.close(); }
  };
}
async function checkZip(page,trigger,label,expected) {
  const downloaded=page.waitForEvent("download");
  await trigger.click();
  const download=await downloaded, filename=download.suggestedFilename();
  const bytes=fs.readFileSync(await download.path());
  const expectedSlots=slots.map((s,i)=>[s,i+1]).filter(([s])=>expected[s[3]]);
  const entries=zipEntries(bytes), items=[];
  assert.equal(entries.size,expectedSlots.length);
  for(const [[name,w,h,id],i] of expectedSlots) {
    const key=`${name}_${w}x${h}.png`;
    assert.ok(entries.has(key),key);
    const decoded=await pngData(page, entries.get(key));
    assert.deepEqual(decoded,{width:w,height:h,pixel:[...expected[id],255]},key);
    items.push({key,...decoded});
  }
  result.downloads.push({label,filename,bytes:bytes.length,sha256:sha(bytes),items});
  return filename;
}

module.exports={ assert, fs, path, sleep, run, result, manifest, promoFixture, checkZip, pngData, png, sha, seedColor,
  freshColor, appColor, waitFor, names, ids, gameName, oldID, projectName, renamed, newCopy5, out };

if (require.main===module) run(async (browser,base)=>{
  const fx=await promoFixture(browser,base);
  assert.equal(await fx.page.title(),"QA fixture seed");
  await fx.close();
  console.log("Isolated fixture seed:",JSON.stringify(result.isolation));
}).catch(error=>{ console.error(error); process.exitCode=1; });
