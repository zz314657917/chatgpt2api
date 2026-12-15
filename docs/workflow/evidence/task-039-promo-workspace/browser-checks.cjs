const h=require("./browser-promo.cjs");
const {assert,fs,path,sleep,run,result,manifest,promoFixture,checkZip,pngData,png,sha,seedColor,
  freshColor,appColor,waitFor,names,ids,gameName,oldID,projectName,renamed,newCopy5,out}=h;
const allSeed=Object.fromEntries(ids.map(id=>[id,seedColor(id)]));
const button=(page,name)=>page.getByRole("button",{name,exact:typeof name==="string"});
const field=(page,name)=>page.getByRole("textbox",{name,exact:typeof name==="string"});
const check=(page,name)=>page.getByRole("checkbox",{name,exact:typeof name==="string"});
const zip=(page,n)=>button(page,`导出 ZIP (${n}/16)`);
const card=(page,name)=>page.getByRole("article",{name,exact:true});
const proof=(page,name)=>page.screenshot({path:path.join(out,`${name}.png`),animations:"disabled"});

async function stored(page) {
  return page.evaluate(async()=>{
    const s=await import("/src/store/game-promo-projects.ts");
    return s.listPromoProjects(await s.capturePromoScope());
  });
}
const original=async(page)=>(await stored(page)).find(p=>p.id===oldID);
async function visible(locator){ await locator.waitFor({state:"visible",timeout:9000}); }
async function enabled(locator){ await visible(locator); await waitFor(()=>locator.isEnabled(),"control enabled"); }
async function disabled(locator){ await visible(locator); await waitFor(()=>locator.isDisabled(),"control disabled"); }
async function equalValue(locator,value){ await visible(locator); await waitFor(async()=>await locator.inputValue()===value,`field value ${value}`); }
async function visibleControl(locator) {
  await visible(locator);
  const rect=await locator.boundingBox(), view=locator.page().viewportSize();
  assert.ok(rect.x>=-1 && rect.y>=-1 && rect.x+rect.width<=view.width+1 && rect.y+rect.height<=view.height+1,JSON.stringify(rect));
}
async function openBatch(page,entry,count,{auto=false,correction=""}={}) {
  const trigger=button(page,entry);
  await enabled(trigger); await trigger.click();
  const dialog=page.getByRole("dialog"); await visible(dialog);
  const autoCheck=check(dialog,"主图完成后自动继续");
  if(await autoCheck.count()) assert.equal(await autoCheck.isChecked(),false);
  if(auto) await autoCheck.check();
  if(correction) await field(dialog,"整套修改要求").fill(correction);
  await button(dialog,`开始生成 ${count} 张`).click();
}
async function rail(page) {
  const area=page.getByRole("complementary",{name:"项目导航"}); await visible(area);
  const pin=button(area,"固定展开项目列表");
  if(await pin.isVisible()) await pin.click();
  return area;
}
async function allView(page,n) {
  await page.locator("article[aria-label]").first().waitFor({state:"visible"});
  assert.equal(await page.locator("article[aria-label]").count(),9);
  await visible(zip(page,n));
}
async function scopes(browser,base) {
  const filter=process.env.QA_CHECK_FILTER;
  async function scenario(label,fn,completed=true) {
    if(filter && !new RegExp(filter,"i").test(label)) return;
    const record={label,state:"FAIL"}; result.scenarios.push(record);
    let fx;
    try {
      fx=await promoFixture(browser,base,completed);
      fx.page.setDefaultTimeout(6500);
      record.details=await fn(fx);
      record.state="PASS";
      console.log("PASS",label);
    } catch(error) {
      record.error=error.stack || String(error);
      if(fx) {
        record.dom=await fx.page.locator("body").ariaSnapshot({timeout:2500}).catch(()=>"(unavailable)");
        await proof(fx.page,`failure-${label}`).catch(()=>{});
      }
      console.log("FAIL",label,error.message);
    } finally { await fx?.close(); }
  }
  await scenario("layout",async({page,open})=>{
    const measurements=[];
    for(const width of [1440,1240,390]) {
      await page.setViewportSize({width,height:900});
      await open("/game-promo");
      await visibleControl(zip(page,16));
      await visibleControl(button(page,"推广套图"));
      await visibleControl(button(page,"申请材料"));
      const edit=field(page,"项目名称"), deck=card(page,"主视觉");
      if(width>=1240) {
        await visible(edit); await visible(deck);
        const e=await edit.boundingBox(), d=await deck.boundingBox();
        assert.ok(e.x+e.width < d.x,"Expected editor left of preview");
        assert.ok(Math.abs(e.y-d.y)<220,"Desktop editor and preview should start at similar height");
      } else {
        await visibleControl(button(page,"编辑")); await visibleControl(button(page,"预览"));
        await button(page,"编辑").click(); await visible(edit); assert.equal(await deck.isVisible(),false);
        await button(page,"预览").click(); await visible(deck); assert.equal(await edit.isVisible(),false);
      }
      await allView(page,16);
      await proof(page,`layout-${width}`);
      await card(page,"轮播图5").scrollIntoViewIfNeeded();
      await visibleControl(zip(page,16));
      await visibleControl(button(page,"检查尺寸"));
      await button(page,"尺寸预览").click();
      await visible(button(page,"导出好友动态"));
      assert.equal(await edit.isVisible(),width>=1240);
      await visibleControl(zip(page,16));
      await proof(page,`sizes-${width}`);
      await button(page,"申请材料").click();
      if(await button(page,"编辑").isVisible()) await button(page,"编辑").click();
      await visible(page.getByRole("heading",{name:/独立申请材料/}));
      assert.equal(await button(page,"尺寸预览").isVisible(),false);
      await visibleControl(button(page,"推广套图"));
      if(width===390) assert.equal(await button(page,"预览").isVisible(),true);
      if(width===390) await proof(page,"application-390");
      const metrics=await page.evaluate(()=>({window:innerWidth,doc:document.documentElement.scrollWidth,body:document.body.scrollWidth,overflow:[...document.querySelectorAll("main, main section")].filter(e=>e.clientWidth && e.scrollWidth>e.clientWidth+1).map(e=>({w:e.clientWidth,sw:e.scrollWidth,n:e.getAttribute("aria-label")}))}));
      assert.ok(metrics.doc<=width&&metrics.body<=width,JSON.stringify(metrics));
      measurements.push({width,...metrics});
    }
    return measurements;
  });
  await scenario("campaigns",async({page,open,posts,switchMockAccount})=>{
    await open("/game-promo"); await allView(page,16);
    const area=await rail(page);
    await button(area,`重命名 ${projectName}`).click();
    const input=field(area,"项目名称");
    await input.fill(renamed); await input.press("Enter");
    await equalValue(field(page,"项目名称"),renamed);
    await equalValue(field(page,"游戏名称"),gameName);
    await enabled(zip(page,16));
    assert.equal((await original(page)).heroApproved,"seed-hero");
    await button(area,`复制 ${renamed}`).click();
    const cloneName=`${renamed} 副本`;
    await equalValue(field(page,"项目名称"),cloneName);
    await equalValue(field(page,"游戏名称"),gameName);
    await checkZip(page,zip(page,16),"copy: preserve 16 source pixels",allSeed);
    await button(area,`为 ${renamed} 新建活动`).click();
    const newName=`${renamed} 新活动`;
    await equalValue(field(page,"项目名称"),newName);
    await equalValue(field(page,"游戏名称"),gameName);
    await equalValue(field(page,/游戏介绍与卖点/),"探索岛屿与建造家园");
    await equalValue(field(page,/活动信息/),"");
    await visible(page.getByLabel("海岛参考.png用途分类"));
    await disabled(zip(page,0));
    await button(page,"尺寸预览").click();
    await disabled(button(page,"导出好友动态"));
    await proof(page,"campaign-empty-export");
    await page.reload(); await equalValue(field(page,"项目名称"),newName); await disabled(zip(page,0));
    await switchMockAccount("fixture-second-user");
    await disabled(zip(page,0));
    assert.deepEqual((await stored(page)).map(p=>[p.title,p.projectName||""]),[["",""]]);
    await field(page,"项目名称").fill("第二账号活动");
    await waitFor(async()=>(await stored(page))[0]?.projectName==="第二账号活动","second account write");
    await switchMockAccount("fixture-user");
    await equalValue(field(page,"项目名称"),newName); await disabled(zip(page,0));
    await (await rail(page)).getByRole("button",{name:new RegExp(`^${renamed} ${gameName} 9/9`)}).click();
    await equalValue(field(page,"项目名称"),renamed);
    await checkZip(page,zip(page,16),"return to original: 16 original slots",allSeed);
    const items=await stored(page);
    assert.equal(items.length,3);
    assert.equal(items.find(p=>p.projectName===newName).references[0].id,"fixture-ref");
    assert.equal(Object.keys(items.find(p=>p.projectName===newName).versions).length,0);
    assert.equal(posts.length,0);
    return items.map(p=>({projectName:p.projectName,title:p.title,versionDesigns:Object.keys(p.versions),heroApproved:p.heroApproved}));
  });
  await scenario("carousel-selected",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,16);
    await field(page,"轮播5文案").fill(newCopy5);
    await visible(zip(page,15));
    assert.equal((await original(page)).heroApproved,"seed-hero");
    assert.equal(await card(page,"轮播图5").getByText("待更新",{exact:false}).count(),1);
    assert.equal(await card(page,"轮播图5").getByRole("img").count(),0);
    await button(page,"轮播图5操作").click();
    await visible(page.getByRole("dialog").getByRole("img",{name:"轮播图5版本 1"}));
    await page.keyboard.press("Escape");
    await button(page,"尺寸预览").click();
    await disabled(button(page,"导出轮播图5")); await enabled(button(page,"导出轮播图4"));
    const partial={...allSeed};delete partial["carousel-5"];
    await checkZip(page,zip(page,15),"stale carousel excluded",partial);
    await button(page,"设计稿").click();
    assert.equal(await button(page,"确认文案").count(),0);
    await enabled(button(page,"补齐 1 张"));
    await check(page,"勾选轮播图5").check();
    await openBatch(page,"生成选中 1 张",1,{correction:"保留船帆轮廓"});
    await enabled(zip(page,16));
    assert.deepEqual(posts.map(p=>p.design),["carousel-5"]);
    assert.match(posts[0].prompt,/新活动船帆主题/);
    assert.match(posts[0].prompt,/保留船帆轮廓/);
    assert.equal(posts[0].mode,"edit");
    await page.reload(); await allView(page,16);
    await equalValue(field(page,"轮播5文案"),newCopy5);
    const current=await original(page);
    assert.equal(current.heroApproved,"seed-hero");
    assert.equal(current.versions["carousel-5"].length,2);
    for(const id of ids.filter(x=>x!=="carousel-5")) assert.equal(current.selected[id],`seed-${id}`);
    await checkZip(page,zip(page,16),"selected batch: one new pixel source",{...allSeed,["carousel-5"]:freshColor("carousel-5")});
    await button(page,"轮播图5操作").click();
    const dialog=page.getByRole("dialog");
    await button(dialog,"选择此版").click();
    await page.keyboard.press("Escape");
    await visible(zip(page,15));
    await proof(page,"carousel-history-stale");
    await field(page,/活动信息/).fill("本轮全部换成新活动");
    await disabled(zip(page,0));
    assert.equal((await original(page)).heroApproved,undefined);
    assert.equal(posts.length,1);
    return {post:posts.map(p=>p.design),oldHistory:current.versions["carousel-5"].map(v=>v.id),unchanged:ids.filter(x=>x!=="carousel-5")};
  });
  await scenario("manual-hero",async({page,open,posts,probes})=>{
    await open("/game-promo"); await allView(page,0);
    await openBatch(page,"生成整套",9);
    await enabled(button(page,"确认主图"));
    assert.deepEqual(posts.map(p=>p.design),["hero"]);
    await proof(page,"hero-before-approval");
    await page.reload();
    await enabled(button(page,"确认主图"));
    await sleep(2800);
    assert.deepEqual(posts.map(p=>p.design),["hero"],"No dependent jobs before manual confirmation after reload");
    await button(page,"确认主图").click();
    await waitFor(()=>posts.length===9,"nine submitted jobs",19000);
    await waitFor(()=>zip(page,16).isEnabled(),"16 completed export slots",20000);
    assert.deepEqual(new Set(posts.map(p=>p.design)),new Set(ids));
    assert.equal(new Set(posts.map(p=>p.id)).size,9);
    assert.deepEqual(posts.map(p=>p.mode),Array(9).fill("edit"));
    assert.ok(probes.length>0);
    await checkZip(page,zip(page,16),"manual batch: all 16 fresh slot pixels",Object.fromEntries(ids.map(id=>[id,freshColor(id)])));
    return {beforeApproval:1,afterApproval:posts.length,unique:new Set(posts.map(p=>p.id)).size};
  },false);
  await scenario("selected-hero-manual",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,0);
    await check(page,"勾选主视觉").check();
    await check(page,"勾选首页横幅").check();
    await openBatch(page,"生成选中 2 张",2);
    await enabled(button(page,"确认主图"));
    assert.deepEqual(posts.map(p=>p.design),["hero"]);
    await button(page,"确认主图").click();
    await waitFor(()=>posts.length===2,"hero then selected banner after manual approval",16000);
    await enabled(zip(page,6));
    assert.deepEqual(posts.map(p=>p.design),["hero","banner"]);
    assert.equal((await original(page)).heroApproved,posts[0].id);
    await button(page,"批次记录").click();
    await proof(page,"hero-selected-batch");
    return posts.map(p=>p.design);
  },false);
  await scenario("automatic-hero-full",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,0);
    await openBatch(page,"生成整套",9,{auto:true});
    await waitFor(()=>posts.length===9,"full batch without manual approval",20000);
    await enabled(zip(page,16));
    assert.deepEqual(new Set(posts.map(p=>p.design)),new Set(ids));
    assert.equal(posts[0].design,"hero");
    assert.equal((await original(page)).heroApproved,posts[0].id);
    await button(page,"批次记录").click();
    await proof(page,"hero-automatic-batch");
    return posts.map(p=>p.design);
  },false);
  await scenario("design-replace-zoom-crop",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,16);
    await button(page,"放大查看首页横幅").click();
    await visible(page.getByRole("dialog"));
    await page.keyboard.press("Escape");
    await button(page,"首页横幅操作").click();
    const dialog=page.getByRole("dialog");
    const chosen=page.waitForEvent("filechooser");
    await button(dialog,"上传替换").click();
    await (await chosen).setFiles({name:"fixture-new-banner.png",mimeType:"image/png",buffer:png(appColor)});
    await waitFor(async()=>(await original(page)).versions.banner.length===2,"replacement history");
    await checkZip(page,zip(page,16),"uploaded replacement is current",{...allSeed,banner:appColor});
    await button(page,"尺寸预览").click();
    const banner=page.locator("article").filter({has:button(page,"导出首页-轮播图")});
    const slider=banner.getByRole("slider",{name:"裁剪缩放"});
    await slider.focus(); await slider.press("ArrowRight");
    await waitFor(async()=>(await original(page)).crops["slot-3"]?.zoom===1.01,"stored keyboard crop zoom");
    await button(banner,"像素").click();
    const dimensions=await banner.locator("canvas").evaluate(canvas=>({width:canvas.width,height:canvas.height,
      displayWidth:canvas.getBoundingClientRect().width,scrollWidth:canvas.parentElement.scrollWidth}));
    assert.deepEqual(dimensions,{width:1082,height:300,displayWidth:1082,scrollWidth:1082});
    await page.reload(); await allView(page,16); await button(page,"尺寸预览").click();
    await equalValue(slider,"1.01");
    const downloaded=page.waitForEvent("download");
    await button(page,"导出首页-轮播图").click();
    const file=await downloaded, bytes=fs.readFileSync(await file.path());
    const decoded=await pngData(page,bytes);
    assert.deepEqual(decoded,{width:1082,height:300,pixel:[...appColor,255]});
    result.downloads.push({label:"single replacement and persisted crop",filename:file.suggestedFilename(),sha256:sha(bytes),...decoded});
    assert.equal(posts.length,0);
    return {dimensions,zoom:await slider.inputValue()};
  });
  await scenario("application",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,16);
    await button(page,"申请材料").click();
    const region=page.getByRole("region",{name:/独立申请材料/});
    await visible(region);
    const editors=region.getByRole("textbox",{name:/申请文案$/});
    assert.equal(await editors.count(),4);
    for(let i=0;i<3;i++) await editors.nth(i).fill(`申请事实第${i+1}项`);
    await button(region,"确认申请文案").click();
    let downloaded=page.waitForEvent("download");
    await button(region,"下载全部申请文案 TXT").click();
    let file=await downloaded;
    const txt=fs.readFileSync(await file.path(),"utf8");
    for(let i=0;i<3;i++) assert.match(txt,new RegExp(`申请事实第${i+1}项`));
    result.downloads.push({label:"application TXT",filename:file.suggestedFilename(),sha256:sha(txt)});
    await page.getByLabel("换图",{exact:true}).setInputFiles({name:"fixture-apply.png",mimeType:"image/png",buffer:png(appColor)});
    await check(page,"已检查：文字、主体完整且无英文").check();
    const exportImage=button(page,"导出图片");
    await enabled(exportImage);
    downloaded=page.waitForEvent("download"); await exportImage.click(); file=await downloaded;
    const bytes=fs.readFileSync(await file.path());
    const decoded=await pngData(page,bytes);
    assert.deepEqual(decoded,{width:1082,height:300,pixel:[...appColor,255]});
    result.downloads.push({label:"application banner",filename:file.suggestedFilename(),sha256:sha(bytes),...decoded});
    await proof(page,"application-exports");
    await button(page,"推广套图").click();
    await checkZip(page,zip(page,16),"application banner excluded from 16-slot ZIP",allSeed);
    assert.equal(posts.length,0);
    return decoded;
  });
  await scenario("reference-categories",async({page,open,posts})=>{
    await open("/game-promo"); await allView(page,16);
    const files=["fixture-scene.png","fixture-logo.png"].map((name,i)=>({name,mimeType:"image/png",buffer:png(i?appColor:seedColor("hero"))}));
    await page.getByLabel("上传参考图",{exact:true}).setInputFiles(files);
    const scene=page.getByRole("combobox",{name:"fixture-scene.png用途分类"});
    const logo=page.getByRole("combobox",{name:"fixture-logo.png用途分类"});
    await equalValue(scene,"风格");
    await scene.selectOption("场景"); await logo.selectOption("Logo");
    await disabled(zip(page,0));
    await page.reload();
    await equalValue(scene,"场景"); await equalValue(logo,"Logo");
    const project=await original(page);
    assert.deepEqual(project.references.slice(1).map(x=>[x.name,x.purpose]),[["fixture-scene.png","场景"],["fixture-logo.png","Logo"]]);
    assert.ok(project.references.slice(1).every(x=>x.source.startsWith("data:image/png;base64,")));
    assert.equal(project.heroApproved,undefined);
    assert.equal(posts.length,0);
    return project.references.map(x=>({name:x.name,category:x.purpose}));
  });
}

(async()=>{
  try { await run(scopes); } catch(e) { result.harnessError=e.stack||String(e); console.error(e); }
  result.source.after=manifest();
  result.source.same=JSON.stringify(result.source.before)===JSON.stringify(result.source.after);
  result.isolated=result.isolation.every(x=>!x.unknownAPI.length&&!x.unexpectedFixture.length&&!x.unmatchedLocal.length&&!x.pageErrors.length&&!x.unexpectedPosts.length);
  fs.writeFileSync(path.join(out,`${process.env.QA_RESULT_NAME||"browser-results"}.json`),JSON.stringify(result,null,2)+"\n");
  if(result.harnessError||!result.isolated||!result.source.same||!result.scenarios.length||result.scenarios.some(x=>x.state!=="PASS")) process.exitCode=1;
})();
