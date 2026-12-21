import { chromium, expect } from '../../webapp/node_modules/@playwright/test/index.mjs';
import fs from 'node:fs/promises';

let browser, server, result;
let browserClosed = false;
let phase = 'configuration';
let checkpoint = '';
let external = 0;
let editorialReads = 0, compactReads = 0, individualReads = 0;
let sessionPosts=0,sessionDeletes=0,sessionRenewals=0,domainWrites=0,errors=0;
const need = value => { if (!value) throw new Error('assertion'); };
try {
  const config = JSON.parse(await fs.readFile(process.argv[2], 'utf8'));
  const [admin, token] = await Promise.all([config.admin_file, config.credential_file].map(async path => (await fs.readFile(path, 'utf8')).trim()));
  const prefix = '/api/v1/projects/' + config.project;
  let writes = 0;
  const create = async entry => {
    const response = await fetch(config.origin + prefix + '/map/entries', {
      method: 'POST', headers: {'Authorization':'Bearer '+admin, 'X-FC-Instance':config.instance, 'X-FC-Worker':config.worker, 'Idempotency-Key':'packaged-editorial-fixture-' + (++writes), 'Content-Type':'application/json'},
      body: JSON.stringify(entry), signal: AbortSignal.timeout(5000), redirect: 'error',
    });
    need(response.status === 201);
    return response.json();
  };
  const first = await create({kind:'section', title:'Project intent', description:'## Direction\n\nA long-form **editorial section** with useful context.\n\n- Keep the narrative readable\n- Preserve the stored order\n\n![Synthetic illustration](https://example.invalid/blocked.png)\n\n> Canvas quote for contrast.\n\nInline `canvas sample` code.\n\n```sh\nprintf \'canvas contrast\'\n```\n\n<img src="https://example.invalid/raw.png">' + '\n\nThe editorial intent explains the scope and why the first section includes longer prose. These synthetic paragraphs place the following section below the fold without a fixed spacer.'.repeat(12), state:'In progress', phases:[], links:[], position:10});
  const second = await create({kind:'section', title:'Project boundaries', description:'## Boundaries\n\nOptional progress metadata is absent here.'+'\n\nLong-form boundaries provide enough natural document content to test section navigation under the sticky header at every viewport. These synthetic paragraphs also exercise readable wrapping without relying on fixed spacer heights.'.repeat(12), state:'', phases:[], links:[], position:20});

  // Every semantic pair remains valid while canvas and surface muted roles differ.
  const theme={canvas_background:'#bcbcbc',canvas_text:'#000000',canvas_muted:'#000000',canvas_border:'#000000',surface_background:'#ffffff',surface_text:'#757575',surface_muted:'#757575',surface_border:'#757575',accent_background:'#000000',accent_text:'#ffffff',accent_soft_background:'#ffffff',header_background:'#ffffff',header_text:'#000000',header_muted:'#000000',hero_background:'#ffffff',hero_text:'#000000',hero_muted:'#000000',focus:'#5a5a5a',active_background:'#bcbcbc',active_text:'#000000',blocked_background:'#bcbcbc',blocked_text:'#000000',parked_background:'#bcbcbc',parked_text:'#000000',completed_background:'#bcbcbc',completed_text:'#000000'};
  const appearance=await fetch(config.origin+prefix+'/presentation',{method:'PUT',headers:{Authorization:'Bearer '+admin,'X-FC-Instance':config.instance,'X-FC-Worker':config.worker,'Idempotency-Key':'editorial-appearance-fixture','Content-Type':'application/json'},body:JSON.stringify({expected_revision:0,presentation:{name:'Packaged smoke',theme}}),signal:AbortSignal.timeout(5000),redirect:'error'});
  need(appearance.status===200&&(await appearance.json()).revision===1);

  server = await chromium.launchServer({headless:true, ...(config.executable ? {executablePath:config.executable} : {}), timeout:5000, proxy:{server:config.proxy, bypass:'127.0.0.1,localhost'}, args:['--disable-background-networking','--no-first-run']});
  server.once('close', () => { browserClosed = true; });
  console.log(JSON.stringify({event:'browser_started'}));
  browser = await chromium.connect(server.wsEndpoint(), {timeout:5000});
  const context = await browser.newContext({viewport:{width:390,height:900}});
  context.on('request', request => {
    const url = new URL(request.url());
    if (url.origin !== config.origin) { external++; return; }
    if(request.method() !== 'GET'){if(url.pathname===prefix+'/browser-session'&&request.method()==='POST')sessionPosts++;else if(url.pathname===prefix+'/browser-session'&&request.method()==='DELETE')sessionDeletes++;else if(url.pathname===prefix+'/browser-session/renew'&&request.method()==='POST')sessionRenewals++;else domainWrites++;return;}
    if (url.pathname === prefix + '/map/editorial') editorialReads++;
    if (url.pathname === prefix + '/map/entries') compactReads++;
    if (/\/map\/entries\/[^/]+$/u.test(url.pathname.slice(prefix.length))) individualReads++;
  });
  await context.route('**/*', async route => {
    if (new URL(route.request().url()).origin !== config.origin) { await route.abort(); return; }
    const request=route.request(),pathname=new URL(request.url()).pathname;
    if(!['GET','HEAD'].includes(request.method()) && !(pathname===prefix+'/browser-session'&&['POST','DELETE'].includes(request.method())) && !(pathname===prefix+'/browser-session/renew'&&request.method()==='POST')){await route.abort();return;}
    await route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(5000); page.setDefaultNavigationTimeout(5000);
  page.on('pageerror',()=>errors++);page.on('console',message=>{if(message.type()==='error')errors++;});page.on('response',response=>{if(response.status()>=400)errors++;});
  phase = 'connect'; checkpoint = 'connect-form';
  await page.goto(config.origin);
  await page.getByLabel('Project ID',{exact:true}).fill(config.project);
  await page.getByLabel('Project credential',{exact:true}).fill(token);
  const [connected] = await Promise.all([
    page.waitForResponse(value => value.request().method() === 'POST' && new URL(value.url()).pathname === prefix + '/browser-session'),
    page.getByRole('button',{name:'Connect to project',exact:true}).click(),
  ]);
  need(connected.status() === 200);
  await page.getByRole('heading',{name:'Packaged smoke',exact:true}).waitFor();
  phase = 'project-editorial'; checkpoint = 'ordered-content';
  await page.getByRole('navigation',{name:'Project navigation'}).locator('a[href$="/map"]').click();
  const entries = page.locator('.project-editorial-entry');
  checkpoint='section-count';
  await expect(entries).toHaveCount(2);
  checkpoint='section-order';
  need((await entries.locator('h3').allTextContents()).join('|') === 'Project intent|Project boundaries');
  checkpoint='markdown';
  await expect(page.locator('.editorial-markdown').getByRole('heading',{name:'Direction',exact:true})).toBeVisible();
  await expect(page.getByText('A long-form editorial section',{exact:false})).toBeVisible();
  await expect(page.getByText('In progress',{exact:true})).toBeVisible();
  await expect(page.getByText('Image: Synthetic illustration',{exact:true})).toBeVisible();
  await expect(page.getByText('Optional progress metadata is absent here.',{exact:true})).toBeVisible();
  need(await page.getByText('Where it stands',{exact:true}).count() === 0 && await page.getByText('Reconsider when',{exact:true}).count() === 0 && await page.getByText('Phases',{exact:true}).count() === 0);
  checkpoint='no-markdown-images';
  need(await page.locator('img').count() === 1); // Only the local brand mark; Markdown images render as text.
  checkpoint='private-editorial-content';
  const text = await page.locator('.project-editorial').innerText();
  need(![config.project, config.worker, config.other_worker, first.id, second.id].some(id => text.includes(id)));
  checkpoint='read-count';
  need(editorialReads === 1 && compactReads === 0 && individualReads === 0);
  const markdownUsesTheme = (element,{foreground,background})=>{
    const style=getComputedStyle(element),quote=getComputedStyle(element.querySelector('.editorial-quote'));
    const image=getComputedStyle(element.querySelector('.editorial-image-alt'));
    const inline=getComputedStyle(element.querySelector('p code'));
    const block=getComputedStyle(element.querySelector('.editorial-code-block'));
    return style.color===foreground && quote.color===foreground && quote.borderLeftColor===foreground
      && image.color===foreground && inline.color===foreground && inline.backgroundColor===background
      && block.color===foreground && block.backgroundColor===background;
  };
  checkpoint='surface-markdown';
  const panelMarkdown = entries.first().locator('.editorial-markdown');
  need(await panelMarkdown.evaluate(markdownUsesTheme,{
    foreground:'rgb(117, 117, 117)',background:'rgb(255, 255, 255)'
  }));

  for (const width of [1440,390,320]) {
    checkpoint = 'layout-' + width;
    await page.setViewportSize({width,height:900});
    need(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    checkpoint='section-anchor-'+width;
    await page.evaluate(() => {
      history.replaceState(history.state, '', location.pathname + location.search);
      window.scrollTo({top:0, behavior:'instant'});
    });
    const heading = entries.nth(1).getByRole('heading',{name:'Project boundaries',exact:true});
    const geometry = () => heading.evaluate(element => {
      const {top, bottom} = element.getBoundingClientRect();
      return {top, bottom, mastBottom:document.querySelector('.mast').getBoundingClientRect().bottom, height:window.innerHeight, scroll:window.scrollY};
    });
    const before = await geometry();
    need(before.scroll === 0 && before.top >= before.height);
    const destination = '#'+second.id;
    const sectionLink = page.getByRole('navigation',{name:'Project sections',exact:true}).getByRole('link',{name:'Project boundaries',exact:true});
    await expect(entries.nth(1)).toHaveAttribute('id',second.id);
    await expect(sectionLink).toHaveAttribute('href',destination);
    await sectionLink.click();
    await expect.poll(() => page.evaluate(() => location.hash),{timeout:5000}).toBe(destination);
    await expect.poll(async () => {
      const after = await geometry();
      return after.scroll > before.scroll && after.top >= Math.max(0, after.mastBottom) && after.bottom <= after.height;
    },{timeout:5000}).toBe(true);
    checkpoint='layout-'+width;
    if(config.diagnostic_directory){
      await fs.mkdir(config.diagnostic_directory,{recursive:true,mode:0o700});
      await page.screenshot({path:config.diagnostic_directory+'/editorial-viewport-scrolled-'+width+'.png',fullPage:false,mask:[page.locator('input,textarea')],timeout:2000});
      await page.evaluate(()=>window.scrollTo(0,0));
      await page.screenshot({path:config.diagnostic_directory+'/editorial-fullpage-scroll0-'+width+'.png',fullPage:true,mask:[page.locator('input,textarea')],timeout:2000});
      await page.screenshot({path:config.diagnostic_directory+'/editorial-viewport-scroll0-'+width+'.png',fullPage:false,mask:[page.locator('input,textarea')],timeout:2000});
    }

  }
  need(external === 0);
  checkpoint = 'mounted-editorial-continuation';
  const editorialURL = url => url.origin === config.origin && url.pathname === prefix + '/map/editorial';
  const editorialCursors = [];
  let firstEditorialPage;
  await page.route(editorialURL, async route => {
    // Page routes take precedence; non-reads must reach the context guard.
    if (route.request().method() !== 'GET') return route.fallback();
    const cursor = new URL(route.request().url()).searchParams.get('cursor');
    editorialCursors.push(cursor);
    if (editorialCursors.length === 1 && cursor === null) {
      const response = await route.fetch({maxRedirects:0});
      need(response.ok());
      firstEditorialPage = await response.json();
      await route.fulfill({response, json:{...firstEditorialPage,has_more:true,cursor:'discarded-next'}});
    } else if (editorialCursors.length === 2 && cursor === 'discarded-next') {
      // A row moved into the continuation. Preserve its first title and position.
      await route.fulfill({json:{items:[{...firstEditorialPage.items[0],title:'Moved duplicate'}],has_more:false}});
    } else {
      await route.continue();
    }
  });
  const changed = await create({kind:'section', title:'Live editorial addition', description:'A new section delivered by the project event stream.', state:'', phases:[], links:[], position:15});
  need(Boolean(changed.id));
  checkpoint = 'live-update';
  await expect(entries).toHaveCount(3);
  need((await entries.locator('h3').allTextContents()).join('|') === 'Project intent|Live editorial addition|Project boundaries');
  need(editorialReads >= 2 && compactReads === 0 && individualReads === 0 && external === 0);
  checkpoint = 'mounted-editorial-overlap';
  const overlapLoadMore = page.getByRole('button',{name:'Load more Project content',exact:true});
  await overlapLoadMore.click();
  // Overlap discards the suspect suffix and restarts once at the first page.
  await expect.poll(() => [...editorialCursors],{timeout:5000}).toEqual([null,'discarded-next',null]);
  await expect(overlapLoadMore).toHaveCount(0);
  await expect(page.getByRole('button',{name:'Retry refreshing Project content',exact:true})).toHaveCount(0);
  await expect(entries).toHaveCount(3);
  await expect(entries.locator('h3').first()).toHaveText('Project intent');
  await expect(page.getByRole('heading',{name:'Moved duplicate',exact:true})).toHaveCount(0);
  expect(editorialCursors).toEqual([null,'discarded-next',null]);
  await page.unroute(editorialURL);
  checkpoint = 'closed-catalogue';
  await page.locator('.editorial-catalogue > summary').click();
  await expect.poll(() => compactReads,{timeout:5000}).toBe(1);
  need(individualReads === 0);
  checkpoint='mounted-editorial-idle-reinvalidation';
  const catalogueURL = url => url.origin === config.origin && url.pathname === prefix + '/map/entries';
  const eventCursors = [];
  await page.route(editorialURL, async route => {
    const cursor = new URL(route.request().url()).searchParams.get('cursor');
    eventCursors.push(cursor);
    if (cursor === 'failed-continuation') {
      // A malformed success exercises the same query error state as a 503
      // without counting an expected HTTP error in the packaged smoke.
      await route.fulfill({json:{items:null,has_more:false}});
    } else if (eventCursors.length === 3 && cursor === null) {
      await route.fulfill({json:{items:null,has_more:false}});
    } else if (eventCursors.length === 1) {
      const response = await route.fetch({maxRedirects:0});
      await route.fulfill({response,json:{...await response.json(),has_more:true,cursor:'failed-continuation'}});
    } else {
      await route.continue();
    }
  });
  await create({kind:'section',title:'Before continuation failure',position:30});
  const loadMore = page.getByRole('button',{name:'Load more Project content',exact:true});
  await loadMore.click();
  await expect(page.getByText('More Project content could not be loaded. Try again.',{exact:true})).toBeVisible();
  await expect(loadMore).toBeEnabled();
  let catalogueStarted = false;
  let releaseCatalogue;
  const heldCatalogue = new Promise(resolve => { releaseCatalogue = resolve; });
  await page.route(catalogueURL, async route => {
    catalogueStarted = true;
    await heldCatalogue;
    await route.continue();
  });
  try {
    await create({kind:'section',title:'Reinvalidated with sibling held',position:40});
    await expect.poll(() => catalogueStarted,{timeout:5000}).toBe(true);
    await expect(loadMore).toHaveCount(0);
    await expect(page.getByRole('status').filter({hasText:'Showing previously loaded Project content.'})).toBeVisible();
    await expect(page.getByText('Project content could not be refreshed. The entries below may be out of date.',{exact:true})).toHaveCount(0);
    await expect(page.getByRole('button',{name:'Retry refreshing Project content',exact:true})).toBeVisible();
    expect(eventCursors).toEqual([null,'failed-continuation']);
  } finally {
    releaseCatalogue();
  }
  checkpoint='mounted-editorial-cursorless-retry';
  const retryRefresh = page.getByRole('button',{name:'Retry refreshing Project content',exact:true});
  await expect.poll(() => eventCursors.length).toBe(3);
  await expect(retryRefresh).toBeEnabled();
  await expect(page.getByRole('alert').filter({hasText:'Project content could not be refreshed. The entries below may be out of date.'})).toBeVisible();
  await expect(entries).toHaveCount(4);
  expect(eventCursors).toEqual([null,'failed-continuation',null]);
  await retryRefresh.click();
  await expect(retryRefresh).toHaveCount(0);
  await expect(entries).toHaveCount(5);
  expect(eventCursors).toEqual([null,'failed-continuation',null,null]);
  await page.unroute(catalogueURL);
  await page.unroute(editorialURL);

  checkpoint='catalogue-detail';
  await page.locator('.editorial-catalogue').getByRole('link',{name:'Project intent',exact:true}).click();
  await expect(page.locator('.panel.brief')).toBeVisible();
  await expect.poll(() => individualReads,{timeout:5000}).toBe(1);
  const detailMarkdown=page.locator('.panel.brief .editorial-markdown').first();
  need(await detailMarkdown.evaluate(element=>{
    const quote=getComputedStyle(element.querySelector('.editorial-quote'));
    const image=getComputedStyle(element.querySelector('.editorial-image-alt'));
    const inline=getComputedStyle(element.querySelector('p code'));
    const block=getComputedStyle(element.querySelector('.editorial-code-block'));
    return quote.color==='rgb(117, 117, 117)' && quote.borderLeftColor==='rgb(117, 117, 117)'
      && image.color==='rgb(117, 117, 117)' && inline.color==='rgb(117, 117, 117)' && inline.backgroundColor==='rgb(255, 255, 255)'
      && block.color==='rgb(117, 117, 117)' && block.backgroundColor==='rgb(255, 255, 255)';
  }));
  checkpoint='disconnect';
  need(domainWrites===0&&errors===0&&sessionPosts===1);
  const [ended]=await Promise.all([
    page.waitForResponse(response=>response.request().method()==='DELETE'&&new URL(response.url()).pathname===prefix+'/browser-session'),
    page.getByRole('button',{name:'Disconnect',exact:true}).click(),
  ]);
  await page.getByRole('button',{name:'Connect to project',exact:true}).waitFor();
  need(ended.status()===200&&sessionDeletes===1);
  await context.close();
  need(domainWrites===0&&errors===0&&sessionPosts===1&&sessionDeletes===1);

  // This separate, explicit fixture writer approves only authored public prose.
  // Neither the anonymous browser nor the publication manifest gets credentials
  // or private job, note, message, or map identifiers.
  phase='public-editorial';checkpoint='publication-fixture';
  let publicationCalls=0;
  const fixtureCall=async(method,path,body,status=200)=>{
    const response=await fetch(config.origin+prefix+path,{method,headers:{Authorization:'Bearer '+admin,'X-FC-Instance':config.instance,'X-FC-Worker':config.worker,'Idempotency-Key':'editorial-public-fixture-'+(++publicationCalls),'Content-Type':'application/json'},body:JSON.stringify(body),signal:AbortSignal.timeout(5000),redirect:'error'});
    need(response.status===status);return response.json();
  };
  const privateJob=await fixtureCall('POST','/jobs',{title:'PRIVATE_JOB_SENTINEL',brief:'PRIVATE_BRIEF_SENTINEL',worker_id:config.worker},201);
  await fixtureCall('POST','/notes',{worker_id:config.worker,job_id:privateJob.id,phase:'PRIVATE_PHASE_SENTINEL',kind:'reminder',body:'PRIVATE_NOTE_SENTINEL'},201);
  await fixtureCall('POST','/messages',{recipient_worker_id:config.other_worker,body:'PRIVATE_MESSAGE_SENTINEL',reply_to_message_id:''},201);
  const approvedMarkdown='## Public direction\n\nApproved **editorial prose** with [Project source](https://github.com/example/public-project).\n\n- Public first point\n- Public second point\n\n![Public illustration](https://example.invalid/public-image.png)\n\n> Public canvas quote.\n\nInline `public canvas` code.\n\n```text\nPublic canvas block.\n```\n\n<img src="https://example.invalid/public-raw.png" onerror="window.editorialRawExecuted=1">\n\n[Unsafe destination](javascript:alert(1))';
  const manifest={slug:'editorial-smoke',presentation:{name:'Public editorial',brand_name:'Public flame',tagline:'Approved project story',headings:{hero_title:'Public editorial',map:'Public project'},theme},description:'Approved public overview',links:[],project_map:[{key:'direction',title:'Approved direction',description:approvedMarkdown,phase:'',status:'',links:[{key:'guide',label:'Public guide',url:'https://github.com/example/public-project'}]},{key:'boundaries',title:'Approved boundaries',description:'Public boundaries remain second.',phase:'',status:'',links:[]}],progress:[],worker_lanes:[],reviews:[]};
  const approved={expected_revision:0,enabled:true,manifest};
  const preview=await fixtureCall('POST','/publication/preview',approved);
  const publication=await fixtureCall('PUT','/publication',{...approved,preview_sha256:preview.preview_sha256});
  need(publication.revision===1&&publicationCalls===5);

  const anonymous=await browser.newContext({viewport:{width:1440,height:900}});
  await anonymous.addCookies([{name:'private-fixture-cookie',value:'PRIVATE_COOKIE_SENTINEL',url:config.origin,httpOnly:true,sameSite:'Strict'}]);
  await anonymous.addInitScript(()=>{
    let attempts=0;
    const get=Storage.prototype.getItem;
    Object.defineProperty(window,'editorialPrivateSessionLookups',{get:()=>attempts});
    Storage.prototype.getItem=function(key){
      if(key==='firecontroller.browser-session.v1'){
        attempts++;
        throw new Error('private session read');
      }
      return get.call(this,key);
    };
  });
  let publicReads=0,publicSnapshots=0,publicHistory=0,publicPrivateRequests=0,publicWrites=0,publicErrors=0;
  const publicPath='/api/v1/public/projects/editorial-smoke';
  const privateHeaderNames=new Set(['authorization','cookie','x-fc-browser-session','x-fc-worker','x-fc-instance']);
  const publicHeaderChecks=[];
  anonymous.on('request',request=>{
    const url=new URL(request.url());
    if(url.origin!==config.origin){external++;return;}
    if(!['GET','HEAD'].includes(request.method()))publicWrites++;
    if(url.pathname.startsWith('/api/')){
      if(!url.pathname.startsWith('/api/v1/public/'))publicPrivateRequests++;
      else{
        publicReads++;if(url.pathname===publicPath)publicSnapshots++;if(url.pathname.includes('/history'))publicHistory++;
        // Register with the attempt, then wait for dispatch before inspecting
        // complete headers (including Cookie). Retain only a boolean.
        publicHeaderChecks.push(request.response().then(async response=>{
          if(!response)return true;
          const headers=await response.request().headersArray();
          return headers.some(({name})=>privateHeaderNames.has(name.toLowerCase()));
        }).catch(()=>true));
      }
    }
  });
  await anonymous.route('**/*',async route=>{const request=route.request(),url=new URL(request.url());if(url.origin!==config.origin||!['GET','HEAD'].includes(request.method()))await route.abort();else await route.continue();});
  const shared=await anonymous.newPage();shared.setDefaultTimeout(5000);shared.setDefaultNavigationTimeout(5000);
  shared.on('pageerror',()=>publicErrors++);shared.on('console',message=>{if(message.type()==='error')publicErrors++;});shared.on('response',response=>{if(response.status()>=400)publicErrors++;});
  checkpoint='public-content';
  const [response]=await Promise.all([
    shared.waitForResponse(response=>new URL(response.url()).pathname===publicPath),
    shared.goto(config.origin+'/public/editorial-smoke'),
  ]);
  checkpoint='public-heading';await shared.getByRole('heading',{name:'Public editorial',exact:true}).waitFor();
  checkpoint='public-snapshot';const snapshot=await response.json();
  need(response.status()===200&&response.headers()['cache-control']==='no-store');
  need(snapshot.revision===1);
  expect(snapshot.content.project_map).toEqual(manifest.project_map);
  checkpoint='public-order';const publicEntries=shared.locator('#project-map .public-story');
  await expect(publicEntries).toHaveCount(2);
  need((await publicEntries.locator('h3').allTextContents()).join('|')==='Approved direction|Approved boundaries');
  checkpoint='public-markdown';need(await publicEntries.first().locator('.editorial-markdown').evaluate(markdownUsesTheme,{
    foreground:'rgb(0, 0, 0)',background:'rgb(188, 188, 188)'
  }));await expect(shared.getByRole('heading',{name:'Public direction',exact:true})).toBeVisible();
  need(await publicEntries.locator('strong').innerText()==='editorial prose');
  need((await publicEntries.locator('.editorial-list li').allTextContents()).join('|')==='Public first point|Public second point');
  await expect(shared.getByText('Image: Public illustration',{exact:true})).toBeVisible();
  await expect(publicEntries.first().locator('.editorial-markdown')).toContainText('<img src="https://example.invalid/public-raw.png" onerror="window.editorialRawExecuted=1">');
  need(await publicEntries.locator('img,script').count()===0&&await shared.evaluate(()=>window.editorialRawExecuted===undefined));
  need(await shared.getByRole('link',{name:'Unsafe destination',exact:true}).count()===0);
  await expect(shared.getByText('Unsafe destination',{exact:true})).toBeVisible();
  checkpoint='public-links';
  const publicProse=publicEntries.first().locator('.editorial-markdown');
  await expect(publicProse.getByText('Project source',{exact:true})).toBeVisible();
  await expect(publicProse.getByRole('link')).toHaveCount(0);
  const approvedLink=publicEntries.first().getByRole('link',{name:/^Public guide\b/u});
  await expect(approvedLink).toBeVisible();
  await expect(approvedLink).toHaveAttribute('href','https://github.com/example/public-project');
  await expect(approvedLink).toHaveAttribute('target','_blank');
  const rel=(await approvedLink.getAttribute('rel') ?? '').split(/\s+/u);
  need(rel.includes('noopener') && rel.includes('noreferrer'));
  checkpoint='public-privacy';const forbidden=['PRIVATE_',config.project,config.worker,config.other_worker,first.id,second.id,changed.id,privateJob.id];
  need(!forbidden.some(value=>JSON.stringify(snapshot).includes(value))&&!forbidden.some(value=>snapshot.content.project_map.some(card=>card.description.includes(value))));
  need(!(await shared.content()).includes('PRIVATE_')&&await shared.getByLabel('Project credential',{exact:true}).count()===0);
  for(const width of [1440,390,320]){
    checkpoint='public-layout-'+width;await shared.setViewportSize({width,height:900});
    need(await shared.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    need(!(await shared.locator('body').innerText()).includes('PRIVATE_'));
    if(config.diagnostic_directory){await shared.evaluate(()=>window.scrollTo(0,0));await shared.screenshot({path:config.diagnostic_directory+'/public-editorial-fullpage-scroll0-'+width+'.png',fullPage:true,timeout:2000});await shared.screenshot({path:config.diagnostic_directory+'/public-editorial-viewport-scroll0-'+width+'.png',fullPage:false,timeout:2000});}
  }
  checkpoint='public-request-privacy';
  let headerTimeout;
  const privateHeaderResults=await Promise.race([
    Promise.all(publicHeaderChecks),
    new Promise((_,reject)=>{headerTimeout=setTimeout(()=>reject(new Error('public response deadline')),5000);}),
  ]).finally(()=>clearTimeout(headerTimeout));
  need(privateHeaderResults.length===publicReads);
  publicPrivateRequests+=privateHeaderResults.filter(Boolean).length;
  need(publicReads===2&&publicSnapshots===1&&publicHistory===0&&publicPrivateRequests===0&&publicWrites===0&&publicErrors===0&&external===0);
  const publicPrivateSessionLookups=await shared.evaluate(()=>window.editorialPrivateSessionLookups);
  need(publicPrivateSessionLookups===0);
  await anonymous.close();
  need(publicReads===2&&publicSnapshots===1&&publicHistory===0&&publicPrivateRequests===0&&publicWrites===0&&publicErrors===0&&external===0);
  result={state:'PASS',editorial_reads:editorialReads,compact_reads:compactReads,individual_reads:individualReads,external_page_requests:external,fixture_entries:writes,appearance_fixture_calls:1,session_posts:sessionPosts,session_deletes:sessionDeletes,session_renewals:sessionRenewals,domain_writes:domainWrites,errors,publication_fixture_calls:publicationCalls,public_reads:publicReads,public_snapshots:publicSnapshots,public_history:publicHistory,public_private_requests:publicPrivateRequests,public_private_session_lookups:publicPrivateSessionLookups,public_writes:publicWrites,public_errors:publicErrors,viewports:[1440,390,320]};
} catch {
  result={state:'FAIL',phase,checkpoint};
  process.exitCode = 1;
} finally {
  if (server && !browserClosed) {
    const child = server.process();
    if (child.exitCode === null && child.signalCode === null) {
      // Playwright owns the live child. Do not explicitly force-kill a
      // Chromium group or act on a child that has already exited.
      try { await server.close(); browserClosed = true; } catch {}
    }
  }
  const closed = !server || browserClosed;
  console.log(JSON.stringify({event:'browser_shutdown',closed}));
  if (!closed && result.state === 'PASS') {
    result={state:'FAIL',phase,checkpoint};
    process.exitCode = 1;
  }
  console.log(JSON.stringify(result));
}
