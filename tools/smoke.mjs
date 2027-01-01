// Run from the project root using Node.js 22+ and a local Chrome installation.
import {pathToFileURL} from 'node:url'
import {spawn} from 'node:child_process'
import {mkdtempSync,writeFileSync,mkdirSync,rmSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {join,resolve} from 'node:path'
import assert from 'node:assert/strict'
import {setTimeout as delay} from 'node:timers/promises'
const work=mkdtempSync(join(tmpdir(),'hub-smoke-'))
const url='http://127.0.0.1:18787'
const panel=spawn(resolve('preview/zefir-hub.exe'),['demo'],{cwd:work,env:{...process.env,TMPDIR:work,TEMP:work,TMP:work,ZEFIR_LISTEN:url.slice(7)},windowsHide:true,stdio:'inherit'})
let browser,ws
const out='preview'
mkdirSync(out,{recursive:true})
const timeout=setTimeout(()=>{panel.kill();browser?.kill();process.exit(1)},55000)
try{
 await delay(700)
 const health=await fetch(url+'/healthz',{signal:AbortSignal.timeout(6000)})
 console.log(await health.text())
 browser=spawn(process.env.CHROME||'C:/Program Files/Google/Chrome/Application/chrome.exe',['--headless=new','--disable-sync','--disable-background-networking','--disable-extensions','--no-default-browser-check','--no-first-run','--disable-component-update','--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1','--remote-debugging-address=127.0.0.1','--remote-debugging-port=0','--user-data-dir='+join(work,'profile'),'about:blank'],{windowsHide:true})
 const endpoint=await new Promise(ok=>browser.stderr.on('data',d=>{const m=String(d).match(/ws:\/\/127\.0\.0\.1:(\d+)/);if(m)ok('http://127.0.0.1:'+m[1])}))
 const tabs=await (await fetch(endpoint+'/json/list')).json()
 ws=new WebSocket(tabs.find(t=>t.type==='page').webSocketDebuggerUrl)
 let seq=0,pending=new Map(),errors=[]
 ws.onmessage=e=>{const a=JSON.parse(e.data);if(a.id)pending.get(a.id)?.(a.result);if(a.method==='Runtime.exceptionThrown'){errors.push(a.params.exceptionDetails.exception?.description);console.log(errors)}}
 await new Promise(ok=>ws.onopen=ok)
 const call=(method,params={})=>new Promise(resolve=>{pending.set(++seq,resolve);ws.send(JSON.stringify({id:seq,method,params}))})
 const js=async expression=>{const d=await call('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true});if(d.exceptionDetails)throw Error(d.exceptionDetails.exception.description);return d.result.value}
 const wait=async q=>{for(let i=0;i<60;i++){if(await js(q))return;await delay(60)}throw Error('Missing '+q+' '+await js('document.body.innerText.slice(0,600)'))}
 const snap=async label=>{await delay(240);const result=await call('Page.captureScreenshot',{format:'png'});writeFileSync(join(out,label+'.png'),Buffer.from(result.data,'base64'))}
 const resize=async(width,height)=>{await call('Emulation.setDeviceMetricsOverride',{width,height,mobile:width<600,deviceScaleFactor:1});await delay(80)}
 await call('Runtime.enable');await call('Page.enable')
 if(process.argv.includes('--banners')){
  await resize(1080,540)
  for(const name of ['overview','reboot']){
   const file=pathToFileURL(resolve('tools/telegram-banner.html')).href+'#'+name
   await call('Page.navigate',{url:file})
   await wait("location.hash==='#"+name+"' && document.readyState==='complete' && document.images.length===2 && [...document.images].every(i=>i.naturalWidth)")
   await delay(250)
   // Keep the text inside both narrow (16:9) and wide (2.2:1) chat previews.
   assert.ok(await js(`[...document.querySelectorAll('.hero :is(h1,.logo)')].filter(el=>el.offsetWidth).every(el=>{
    const r=el.getBoundingClientRect()
    return r.left>=60 && r.right<=1020 && r.top>=25 && r.bottom<=515
   })`),'cropped banner text: '+name)
   const image=await call('Page.captureScreenshot',{format:'jpeg',quality:94})
   writeFileSync(resolve('internal/hub/web/tg-'+name+'.jpg'),Buffer.from(image.data,'base64'))
  }
  await call('Browser.close')
  console.log('Rendered Telegram menu headers')
 }else{
 await resize(1360,960);await call('Page.navigate',{url})
 await wait('!!document.querySelector(".stats")')
 await snap('overview')
 for(const [width,services,nodes] of [[1360,9,7],[1000,7,10],[1360,8,8],[390,9,7],[320,7,10]]){
  await resize(width,960)
  const layout=await js(`(()=>{
   const saved=st
   const expand=(items,n)=>Array.from({length:n},(_,i)=>({...items[i%items.length],id:String(i),name:'VPS '+(i+1)}))
   const root=document.createElement('div')
   try{
    st={...saved,services:expand(saved.services,${services}),nodes:expand(saved.nodes,${nodes})}
    root.innerHTML=overview()
    app.append(root)
    const [a,b]=root.querySelectorAll('.overview-lists .card')
    const left=a.getBoundingClientRect(),right=b.getBoundingClientRect()
    return [a.querySelectorAll('.item').length,b.querySelectorAll('.item').length,
      innerWidth>980 ? left.top===right.top&&left.bottom===right.bottom : left.bottom<=right.top,
      root.scrollWidth<=root.clientWidth+1]
   }finally{root.remove();st=saved}
  })()`)
  assert.deepEqual(layout,[services,nodes,true,true],'overview at '+width)
 }
 await resize(1360,960)
 await js("location.hash='prefs'")
 await wait("!!document.querySelector('[name=xrayParallel]')")
 assert.equal(await js("document.querySelector('[name=xrayParallel]').value"),'1')
 await js("document.querySelector('[name=xrayParallel]').value='2';document.querySelector('#settings').requestSubmit()")
 await wait("st.settings.xrayParallel===2")
 await js(`st.demo=false;window.beforeXuiFetch=window.fetch;window.fetch=(url,init)=>{
 if(url==='/api/action/xuiSettings')return Promise.resolve(Response.json({url:'',hasToken:false,saved:false,revision:0}))
 if(url==='/api/action/xuiTest'||url==='/api/action/xuiSave'){
 const d=JSON.parse(init.body)
 if(d.token==='demo-token'&&d.url==='http://127.0.0.1:2053/path/')return Promise.resolve(Response.json({total:3,compatible:2}))
 throw Error('Incorrect integration payload')
 }
 return window.beforeXuiFetch(url,init)}
 document.querySelector('[data-action=xui]').click()`)
 await wait("!!document.querySelector('#xuiDialog[open]')")
 await js(`document.querySelector('#xuiDialog [name=url]').value='http://127.0.0.1:2053/path/';document.querySelector('#xuiDialog [name=token]').value='demo-token';document.querySelector('#xuiTest').click()`)
 await wait("document.querySelector('#xuiDialog').innerText.includes('2 из 3')")
 await resize(320,680)
 assert.ok(await js("document.querySelector('#xuiDialog').scrollWidth<=document.querySelector('#xuiDialog').clientWidth+1"))
 await resize(1360,960)
 await js("document.querySelector('#xuiDialog form').requestSubmit()")
 await wait("!document.querySelector('#xuiDialog')&&st.demo")
 await js("window.fetch=window.beforeXuiFetch")
 await js("location.hash='home'")
 await wait('!!document.querySelector(".stats")')
 await js("document.querySelector('[data-action=menu]').click()")
 await wait("!dlg.open && !document.querySelector('#moreMenu').hidden")
 const extraLinks="Array.from(document.querySelectorAll('.navset a'), a=>a.hash)"
 const expected=['#history','#prefs','#people','#versions','#public']
 assert.deepEqual(await js(extraLinks),expected)
 assert.ok(await js("document.querySelector('#moreMenu').getBoundingClientRect().top > document.querySelector('[data-action=menu]').getBoundingClientRect().bottom"))
 await snap('more-desktop')
 await call('Input.dispatchKeyEvent',{type:'keyDown',key:'Escape',code:'Escape'})
 await wait("document.querySelector('#moreMenu').hidden && document.activeElement.dataset.action==='menu'")
 await js("document.querySelector('[data-action=menu]').click();document.querySelector('h1').click()")
 await wait("document.querySelector('#moreMenu').hidden")
 await js("document.querySelector('[data-action=menu]').click();document.querySelector('#moreMenu a[href=\"#versions\"]').click()")
 await wait("!dlg.open && !!document.querySelector('main.page-versions')")
 await js("location.hash='groups'");await wait('!!document.querySelector("main [data-action=collection]")')
 await js("document.querySelector('main [data-action=collection]').click();dlg.querySelector('[name=name]').value='Example';dlg.querySelector('[name=item_node0]').checked=true;dlg.querySelector('[name=item_srv0]').checked=true;dlg.querySelector('form').requestSubmit()")
 await wait("!dlg.open&&app.innerText.includes('Example')")
 await js("document.querySelector('main [data-action=rebootGroup]').click()")
 await wait("dlg.innerText.includes('Подтвердите за 60 секунд')");await js("dlg.close()")
 await js("location.hash='nodes'");await wait("!!document.querySelector('main [data-action=order]')")
 const old=await js("st.nodes[0].id")
 await js("document.querySelector('main [data-action=order]').click();dlg.querySelector('[data-move=down]').click();dlg.querySelector('form').requestSubmit()")
 await wait("!dlg.open&&st.nodes[0].id!=="+JSON.stringify(old))
 for(const w of [1360,1000,768,390,320]){
 await resize(w,w===1360?960:w===320?568:844)
 if(w<=390){
 await js("location.hash='home'");await wait("!!document.querySelector('main.page-home')")
 const toggle=()=>js("document.querySelector('[data-action=menu]').click()")
 const openMore=async()=>{await toggle();await wait("!dlg.open && !document.querySelector('#moreMenu').hidden")}
 await openMore()
 await snap(w===390?'more-mobile':'more-small')
 const links=await js("Array.from(document.querySelectorAll('#moreMenu .navset a'),a=>a.hash)")
 assert.deepEqual(links.sort(),expected.toSorted(),`missing or duplicate links at ${w}px`)
 assert.ok(await js(`(()=>{
  const menu=document.querySelector('#moreMenu'), box=menu.getBoundingClientRect()
  const bar=document.querySelector('[data-action=menu]').closest('nav').getBoundingClientRect()
  return box.top>=0 && box.bottom<=bar.top && box.bottom<=innerHeight && box.left>=0 && box.right<=innerWidth &&
   [...menu.querySelectorAll('.navset a,[data-action=profile]')].every(el=>{
    const r=el.getBoundingClientRect()
    return el.checkVisibility({opacityProperty:true,visibilityProperty:true}) && r.width>0 && r.height>0 &&
     r.left>=box.left && r.right<=box.right && r.top>=box.top && r.bottom<=box.bottom &&
     el.contains(document.elementFromPoint(r.left+r.width/2,r.top+r.height/2))
   })
 })()`),`obscured mobile menu at ${w}px`)
 if(w===390){
  await call('Emulation.setTouchEmulationEnabled',{enabled:true})
  const y=await js("document.querySelector('.grip').getBoundingClientRect().top+12")
  const touch=async(type,dy)=>call('Input.dispatchTouchEvent',{type,touchPoints:type==='touchEnd'?[]:[{x:w/2,y:y+dy}]})
  await touch('touchStart',0);await touch('touchMove',32);await touch('touchMove',78);await touch('touchEnd')
  await wait("document.querySelector('#moreMenu').hidden")
  await openMore();await delay(240)
  assert.ok(await js("document.elementFromPoint(195,"+(y-120)+").matches('.menuShade')"),'backdrop must intercept touches')
  await touch('touchStart',-120);await touch('touchEnd')
  await wait("document.querySelector('#moreMenu').hidden && !dlg.open")
  await call('Emulation.setTouchEmulationEnabled',{enabled:false})
  await openMore()
 }
 await toggle();await wait("!dlg.open && document.querySelector('#moreMenu').hidden")
 await openMore();await js("document.querySelector('#moreMenu a[href=\"#history\"]').click()")
 await wait("!dlg.open && document.querySelector('#moreMenu').hidden && !!document.querySelector('main.page-history')")
 await openMore();await js("document.querySelector('#moreMenu [data-action=profile]').click()")
 await wait("dlg.open && !!dlg.querySelector('[data-action=logout]')")
 await js("dlg.close()")
 }
 for(const name of ['home','services','nodes','groups','people','history','prefs','versions','public']){
 await js("location.hash='"+name+"'");await delay(140)
 await wait(`!!document.querySelector('main.${name==='public'?'public':'page-'+name}')`)
 if(w===390&&['home','groups','nodes','public'].includes(name))await snap('mobile-'+name)
 if(w===1360&&name==='public')await snap('public')
 const extra=await js('document.documentElement.scrollWidth-innerWidth')
 assert.ok(extra<=0,`overflow on ${name} at ${w}px by ${extra}px`)
 }
 }
 await resize(1170,880)
 await js("location.hash='nodes'");await wait('!!document.querySelector("main [data-action=addNode]")')
 const click=a=>js("document.querySelector('main [data-action="+a+"]').click()")
 await js("location.hash='versions'");await wait('!!document.querySelector("main [data-action=agentUpdate]")')
 await snap('agent-versions')
 await js("document.querySelector('main [data-action=agentUpdate][data-id=node0]').click()")
 await wait("dlg.innerText.includes('Для перехода с v0.1.0')")
 assert.equal(await js("!!dlg.querySelector('[name=allowReboot], [name=name]')"),false)
 await js("dlg.close()");await js("document.querySelector('main [data-action=agentUpdate][data-id=node1]').click()")
 await wait("dlg.innerText.includes('Подтвердить обновление')");await snap('agent-confirm')
 await js("dlg.querySelector('form').requestSubmit()")
 await wait("app.innerText.includes('агент обновлён')")
 await js("location.hash='nodes'");await wait('!!document.querySelector("main [data-action=addNode]")')
 await click('addNode');await wait('dlg.open');await snap('install')
 await js("dlg.querySelector('[name=name]').value='VPS Beta';dlg.querySelector('[name=mode]').value='manual';dlg.querySelector('[name=mode]').onchange();dlg.querySelector('form').requestSubmit()")
 await wait("dlg.innerText.includes('Регистрация агента')");await js("dlg.close()");await wait("app.innerText.includes('VPS Beta')")
 await js("location.hash='services'");await wait('!!document.querySelector("main [data-action=addService]")')
 await click('addService')
 await js(`window.realFetch=window.fetch;window.fetch=(url,init)=>url==='/api/action/xraySources'?Promise.resolve(Response.json([{id:'3x-ui',tags:['Berlin <1>']},{id:'standalone',tags:['Paris']}])):window.realFetch(url,init)
 const m=dlg.querySelector('[name=method]');m.value='xray';m.dispatchEvent(new Event('change'))`)
 await wait("dlg.querySelector('[name=outbound]').options.length===2")
 assert.ok(await js("dlg.querySelector('[name=host]').disabled && dlg.querySelector('[name=outbound]').options[1].text==='Berlin <1>'"))
 await js("const src=dlg.querySelector('[name=source]');src.value='standalone';src.dispatchEvent(new Event('change'))")
 assert.ok(await js("dlg.querySelector('[name=outbound]').options[1].text==='Paris'"))
 await js("window.fetch=window.realFetch;const methodSelect=dlg.querySelector('[name=method]');methodSelect.value='tcp';methodSelect.dispatchEvent(new Event('change'))")
 await js("dlg.querySelector('[name=name]').value='Manual';dlg.querySelector('[name=host]').value='edge.example.org';dlg.querySelector('form').requestSubmit()")
 await wait("app.innerText.includes('Manual')")
 await click('import');await js("dlg.querySelector('textarea').value='vless://test@demo.tld:443?security=reality&type=tcp#Demo';dlg.querySelector('form').requestSubmit()")
 await wait("dlg.innerText.includes('Предпросмотр импорта')")
 await js("dlg.close();location.hash='people'");await wait('!!document.querySelector("main [data-action=grant]")')
 await click('grant')
 await js("dlg.querySelector('input').value='23456';dlg.querySelector('form').requestSubmit()")
 await wait("app.innerText.includes('23456')")
 assert.deepEqual(errors,[])
 console.log('PASS UI 1360 / 1000 / 768 / 390 / 320, navigation, groups, registration, service, import, admin')
 await call('Browser.close')
 }
}finally{
 clearTimeout(timeout);ws?.close();panel.kill();browser?.kill();await delay(650)
 if(work.startsWith(join(tmpdir(),'hub-smoke-')))rmSync(work,{force:true,recursive:true,maxRetries:3})
}
