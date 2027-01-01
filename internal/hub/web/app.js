'use strict';
const $=s=>document.querySelector(s), app=$('#app'), dlg=$('#dialog')
let st, pub, active, interval, handler, refreshId=0
const icons={
 chevron:'M9 5l7 7-7 7',
 globe:'M21.5 12a9.5 9.5 0 1 1-19 0 9.5 9.5 0 1 1 19 0M2.5 12h19M12 2.5c5.2 5 5.2 14 0 19-5.2-5-5.2-14 0-19Z',
 layers:'M12 3 2 8l10 5 10-5zM2 12l10 5 10-5M2 16l10 5 10-5',
 house:'M3 10.5 12 3l9 7.5v9a1.5 1.5 0 0 1-1.5 1.5H15v-7H9v7H4.5A1.5 1.5 0 0 1 3 19.5Z',
 dots:'M4 12h.1M12 12h.1M20 12h.1',
 home:'M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
 server:'M3 3h18v7H3z M3 14h18v7H3z M6 6.5h2 M6 17.5h2',
 pulse:'M2 12h5l3-9 4 18 3-9h5',prefs:'M3 7h3m4 0h11M3 17h11m4 0h3M6 5h4v4H6zM14 15h4v4h-4z',
 people:'M15 20v-1a6 6 0 0 0-12 0v1M9 10a4 4 0 1 0 0-8 4 4 0 0 0 0 8M16 3a4 4 0 0 1 0 7m2 4a5 5 0 0 1 3 5v1',
 history:'M3 11a9 9 0 1 1 2 7M3 4v7h6M12 7v5l4 2',
 versions:'M3 9a9 9 0 0 1 16-3l2 3m0-6v6h-6M21 15a9 9 0 0 1-16 3l-2-3m0 6v-6h6',
 add:'M12 4v16M4 12h16',exit:'M10 3H4v18h6M10 12h11m-5-5 5 5-5 5',
 open:'M13 4h7v7m0-7L10 14M9 5H4v15h15v-5',alert:'M12 3 2 20h20L12 3z M12 9v4m0 3v.2',
 close:'M5 5l14 14M5 19 19 5',arrow:'M3 12h18m-6-6 6 6-6 6',
 cloud:'M5 18a4 4 0 1 1 0-8 7 7 0 0 1 14 0 4 4 0 0 1 0 8Z',
 import:'M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5',more:'M3 6h18M3 12h18M3 18h18'
}
const ico=k=>`<svg class="icon" aria-hidden="true" viewBox="0 0 24 24"><path d="${icons[k]}"/></svg>`
const esc=v=>String(v??'').replace(/[<>"'&]/g,c=>'&#'+c.charCodeAt(0)+';')
const list=v=>v||[], sec=()=>Math.floor(Date.now()/1000), num=n=>new Intl.NumberFormat('ru-RU',{maximumFractionDigits:1}).format(n||0)
const ts=t=>t?new Date(t*1000).toLocaleString('ru-RU',{month:'short',day:'numeric',hour:'2-digit',minute:'2-digit'}):'Ещё нет данных'
const ago=t=>!t?'Нет отчётов':sec()-t<60?'только что':sec()-t<3600?Math.floor((sec()-t)/60)+' мин назад':ts(t)
const size=n=>{let i=0;while(n>=1024&&i<4){i++;n/=1024}return num(n)+' '+['Б','КиБ','МиБ','ГиБ','ТиБ'][i]}
const labels={up:'Сеть доступна',partial:'Частичная доступность',down:'Сеть недоступна',unknown:'Нет данных'}
const kinds={'vless-vision':'VLESS · TCP Vision',vless:'VLESS · TCP / RAW',grpc:'VLESS · gRPC',xhttp:'VLESS · XHTTP','mt-ee':'MTProxy · Fake TLS','mt-dd':'MTProxy · dd',mt:'MTProxy',web:'Telegram WEB'}
const pages={home:'Обзор',services:'Сервисы',nodes:'Серверы',groups:'Группы',history:'Журнал',prefs:'Настройки',people:'Доступ',versions:'Обновления'}
const pageIcon=k=>({groups:'cloud',nodes:'server',services:'pulse'}[k]||k)
const btn=(a,t,c='',i='',id='')=>`<button type="button" class="${c}" data-action="${a}" data-id="${esc(id)}" aria-label="${esc(t||i)}">${i?ico(i):''}${esc(t)}</button>`
const badge=(s,t)=>`<span class="badge ${s}"><i class="dot"></i>${esc(t||labels[s])}</span>`
const section=(name,after='')=>`<div class="section row"><h2>${name}</h2>${after}</div>`
const empty=t=>`<div class="card empty">${t}</div>`
const bar=(n,cl='up')=>`<div class="barrow"><i class="${cl}" style="width:${Math.min(100,Math.max(0,+n||0))}%"></i></div>`
const admin=()=>st.owner===st.user
const state=s=>s.paused?'unknown':s.state||(!s.results?.length?'unknown':s.results.every(r=>r.state===s.results[0].state)?s.results[0].state:'partial')
const ms=s=>s.ms??(list(s.results).reduce((a,r)=>a+r.ok*r.ms,0)/(list(s.results).reduce((a,r)=>a+r.ok,0)||1))
const online=n=>n.last&&sec()-n.last<st.settings.interval*3
const checkLabel=s=>s.method==='xray'?'Xray-core':s.method.toUpperCase()
const cost=s=>s.paused||s.method==='xray'?0:Math.ceil(60/s.interval)*s.probes*s.regions.length
const estimate=()=>st.services.reduce((a,s)=>a+cost(s),0)
const idOf=(k,id)=>st[k].find(v=>v.id===id)
const field=(key,name,val='',type='text',opts='',cl='')=>`<label class="${cl}">${name}<input name="${key}" type="${type}" value="${esc(val)}" ${opts}></label>`
const box=(key,name,on)=>`<label class="box"><input type="checkbox" name="${key}" ${on?'checked':''}>${name}</label>`
const select=(key,label,options,val)=>`<label>${label}<select name="${key}">${Object.entries(options).map(([v,n])=>`<option value="${esc(v)}" ${v===val?'selected':''}>${esc(n)}</option>`).join('')}</select></label>`
const chart=(ps,key='cpu',cl='up')=>{
 if(!ps?.length)return '<div class="sub">Нет измерений</div>'
 const mx=Math.max(1,...ps.map(p=>p[key]))
 const points=ps.map((p,i)=>`${i*420/Math.max(1,ps.length-1)},${Math.round(97-p[key]/mx*88)}`).join(' ')
 return `<svg class="chart ${cl}" viewBox="0 0 420 100" preserveAspectRatio="none" aria-label="График ${esc(key)}"><path stroke="#273344" d="M0 10h420M0 52h420M0 98h420"/><polygon fill="currentColor" opacity=".08" points="0,98 ${points} 420,98"/><polyline fill="none" stroke="currentColor" stroke-width="2" vector-effect="non-scaling-stroke" points="${points}"/></svg><div class="row"><small>${ts(ps[0].at)}</small><small>Пик ${num(mx)}</small><small>${ts(ps.at(-1).at)}</small></div>`
}
const track=(items,n=48)=>{
 const points=list(items).slice(-n)
 return `<div class="track" aria-label="История проверок">${'<i class="unknown"></i>'.repeat(n-points.length)}${points.map(p=>`<i class="${p.state}" title="${ts(p.at)} · ${labels[p.state]} · ${num(p.ms)} мс"></i>`).join('')}</div>`
}
function notice(t){let n=$('#toast');n.hidden=false;n.textContent=t;clearTimeout(interval);interval=setTimeout(()=>n.hidden=true,4500)}
async function api(action,data={}){
 const res=await fetch(action==='public'?'/api/public':action==='auth'?'/api/auth':'/api/action/'+action,action==='public'?{}:{method:'POST',headers:{'Content-Type':'application/json','X-Zefir':'1'},body:JSON.stringify(data)})
 let obj;try{obj=await res.json()}catch{throw Error('Панель временно недоступна')}
 if(res.status===401){st=null;dlg.close();await refresh();throw Error('Войдите через Telegram')}
 if(!res.ok)throw Error(obj.error||'Не удалось выполнить операцию')
 return obj
}
function modal(title,body,ok='',fn=null){
 handler=fn
 dlg.innerHTML=`<div class="row"><h2 id="modalTitle">${esc(title)}</h2>${btn('close','','ghost','close')}</div><form class="form" autocomplete="off">${body}<div class="error" role="alert"></div>${ok?`<div class="actions">${btn('close','Отмена','ghost')}<button class="primary" type="submit">${esc(ok)}</button></div>`:''}</form>`
 if(!dlg.open)dlg.showModal();dlg.scrollTop=0
}
dlg.onclose=()=>{if(!dlg.open){handler=null;dlg.innerHTML=''}}
function fail(e){
 const where=$('dialog[open] .error')
 if(where)where.textContent=e.message;else notice(e.message)
}
dlg.onsubmit=async ev=>{
 ev.preventDefault();const f=ev.target,b=f.querySelector('[type=submit]')
 if(!handler||b.disabled)return
 b.disabled=true;const initial=b.textContent;b.textContent='Подождите…'
 try{const res=await handler(Object.fromEntries(new FormData(f)),f)
 if(res!==false&&dlg.contains(f)){dlg.close();notice(typeof res==='string'?res:'Готово');refresh()}
 }catch(e){if(dlg.contains(f))fail(e)}
 finally{b.disabled=false;b.textContent=initial}
}
function hero(title,accent,text,condition,pose,actions){
 return `<section class="hero"><div class="intro">${condition}<h1>${esc(title)}<span>${esc(accent)}</span></h1><p>${esc(text)}</p><div class="raccoon ${pose}" role="img" aria-label="Енот Zefir"></div></div>
 ${actions?`<div class="dock quick">${actions}</div>`:''}</section>`
}
function brand(){
 return '<a href="#home" class="logo" aria-label="Zefir.ink Hub"><img src="/logo.webp" alt="Zefir.ink"><sub>HUB</sub></a>'
}
function masthead(isPublic=false){
 if(isPublic)return `<header class="mast">${brand()}</header>`
 const profile=btn('profile',admin()?'Владелец':'Администратор','profileLink')
 const more=`<button type="button" class="${primaryPages.includes(active)?'':'sel'}" data-action="menu" aria-expanded="false" aria-controls="moreMenu">${ico('more')}<span class="mobileIcons">${ico('dots')}${ico('close')}</span>Ещё</button>`
 return `<header class="mast">${brand()}<div class="navWrap">
 <button class="menuShade" type="button" aria-label="Закрыть меню" tabindex="-1"></button>
 <nav aria-label="Разделы" class="nav">${nav(primaryPages)}${more}</nav>
 <div id="moreMenu" class="dock" hidden>
 <div class="sheetHead"><div class="grip" aria-hidden="true"></div>
 <button class="sheetAccount" data-action="profile" type="button">
 <span class="portrait" aria-hidden="true"></span>
 <span>Мой профиль<small>${admin()?'Владелец':'Администратор'}</small></span>${ico('chevron')}
 </button></div>
 ${moreLinks()}</div></div>${profile}</header>`
}
function cards(services,privateView){
 if(!services.length)return empty(privateView?'Добавьте первый сервис для проверки.':'Пока нет опубликованных сервисов.')
 return `<div class="grid">${services.map(s=>`<article class="card">
 <div class="row"><h3>${esc(s.name)}</h3>${badge(state(s),s.paused?'Пауза':'')}</div>
 <div class="sub">${privateView?esc(kinds[s.kind])+' · ':''}${esc(checkLabel(s))} · ${ago(s.last)}${privateView&&s.public?' · На сайте':''}</div>
 ${track(s.history)}<div class="row"><small>Последние 48 проверок</small><b>${ms(s)?num(ms(s))+' мс':'—'}</b></div>
 ${list(s.results).map(r=>`<div class="state-row">${badge(r.state,r.region)}<small>${r.ok} из ${r.total} точек · ${r.ms?num(r.ms)+' мс':'—'}</small></div>`).join('')}
 ${privateView?`<div class="actions rule">${btn('service','Подробнее','','',s.id)}${admin()||s.method!=='xray'?btn('editService','Изменить','ghost','',s.id):''}${st.running[s.id]?'<small>Проверка…</small>':btn('check','Проверить','ghost','versions',s.id)}</div>`:''}
 </article>`).join('')}</div>`
}
function publicPage(){
 const a=pub.services,b=a.filter(s=>state(s)==='up').length
 const bad=a.some(s=>['down','partial'].includes(state(s)))
 const status=bad?'Есть перебои':!a.length?'Нет проверок':b===a.length?'Все сервисы доступны':'Ожидаем результаты'
 const enter=st?'<a class="btn primary" href="#home">В панель '+ico('arrow')+'</a>':pub.demo?btn('demo','Открыть демо','primary','arrow'):btn('login','Вход через Telegram','primary','open')
 return `<main class="public">${masthead(true)}
 ${hero('Статус','сети',a.length?`Доступно сервисов · ${b} из ${a.length}`:'Открытая страница Zefir.ink',badge(bad?'partial':b===a.length&&a.length?'up':'unknown',status),bad?'point':b===a.length&&b?'good':'',enter+btn('refresh','Обновить','','versions'))}
 <div class="section"><h2>Сервисы</h2><p class="sub">TCP и HTTPS показывают доступность входа через Globalping. Xray-core проверяет прохождение HTTPS через прокси.</p></div>${cards(a,false)}</main>`
}
function metric(label,n,total,icon,cls=''){
 const val=total?Math.round(n/total*100):0
 return `<div class="card metric ${cls}"><div><div class="mini">${ico(icon)} ${label}</div><strong>${n} <small>из ${total}</small></strong></div>
 <div class="ring" style="--percent:${val}%"><b>${total?val+'%':'—'}</b></div></div>`
}
function overview(){
 const a=list(st.alerts),up=st.services.filter(s=>state(s)==='up').length,onlineCount=st.nodes.filter(online).length
 const hasData=st.services.length+st.nodes.length>0
 const healthy=hasData&&!a.length&&up===st.services.length&&onlineCount===st.nodes.length
 const status=!hasData?'Первая настройка':a.length?'Инциденты · '+a.length:healthy?'Всё в порядке':'Нет открытых инцидентов'
 const sub=st.demo?'Демонстрационные данные':hasData?'Обновлено в '+new Date().toLocaleTimeString('ru-RU',{hour:'2-digit',minute:'2-digit'}):'Добавьте первый сервер или сервис'
 const controls=btn('addService','Добавить сервис','primary','add')+btn('addNode','Подключить VPS','','server')+btn('refresh','Обновить','','versions')
 return `<div class="dashboard">
 ${hero('Обзор','сети',sub,badge(a.length?'down':'up',status),a.length?'point':'',controls)}
 <div class="stats">${metric('Сервисы доступны',up,st.services.length,'pulse')}${metric('Серверы на связи',onlineCount,st.nodes.length,'server','rose')}</div>
 </div>
 ${a.length?`<section class="incidents card"><div class="row"><h2>${ico('alert')} Открытые инциденты</h2><a href="#history">Журнал ${ico('arrow')}</a></div>${a.slice(0,4).map(v=>`<div class="row item"><b>${esc(v.text)}</b><small>${ts(v.at)}</small></div>`).join('')}</section>`:''}
 <div class="ribbon row"><div class="mini">${ico('cloud')} Globalping</div><div class="quota"><span>${num(st.quota.used)} из ${num(st.settings.budget)} тестов за час</span>${bar(st.quota.used*100/Math.max(1,st.settings.budget))}</div>${btn('prefs','Лимиты','','prefs')}</div>
 <div class="split"><div>${section('Доступность',btn('services','Все сервисы','ghost','arrow'))}
 <div class="card">${st.services.slice(0,6).map(s=>`<div class="item"><div class="row"><button class="listname" data-action="service" data-id="${esc(s.id)}">${esc(s.name)}</button>${badge(state(s),s.paused?'Пауза':ms(s)?num(ms(s))+' мс':'')}</div>${track(s.history,60)}</div>`).join('')||btn('addService','Добавить сервис','','add')}</div></div>
 <div>${section('Серверы',btn('nodes','Все VPS','ghost','arrow'))}
 <div class="card">${st.nodes.slice(0,6).map(n=>`<div class="item"><div class="row"><button class="listname" data-action="node" data-id="${esc(n.id)}">${esc(n.name)}</button>${badge(online(n)?'up':'unknown',online(n)?'CPU '+num(n.report.cpu)+'%':'Не на связи')}</div>${bar(n.report.cpu,n.report.cpu>90?'down':'up')}<div class="sub">${size(n.report.rxRate)}/с ↓ · ${size(n.report.txRate)}/с ↑</div></div>`).join('')||btn('addNode','Подключить VPS','','add')}</div></div></div>`
}

const ram=r=>r.memTotal?(1-r.memAvail/r.memTotal)*100:0
function agentLine(n){
 const a=n.agent||{}, r=n.report
 if(!n.last)return ''
 const can=admin()&&a.available&&!a.blocked&&!a.busy
 const label=a.busy?'Обновление…':a.available?'Доступна '+a.target:''
 const detail=a.busy?a.message:a.blocked||a.message
 return `<div class="agent-line rule"><div class="row"><b>Агент ${esc(r.version||'—')}</b>${label?badge(a.busy?'unknown':'partial',label):''}</div>
 ${detail?`<small class="${a.phase==='failed'?'down':''}" role="status">${esc(detail)}</small>`:''}
 ${can?btn('agentUpdate',a.method==='ssh'?'Обновить через SSH':'Обновить агента','','versions',n.id):''}</div>`
}
const readyAgents=()=>st.nodes.filter(n=>n.agent?.available&&!n.agent.blocked&&n.agent.method==='https'&&online(n))
function agentList(){
 const ready=readyAgents()
 const action=admin()&&ready.length>1?btn('agentBatch','Обновить по HTTPS · '+ready.length,'primary','versions'):''
 return section('Агенты VPS',action)+`<div class="grid">${st.nodes.filter(n=>n.last).map(n=>`<div class="card"><div class="row"><h3>${esc(n.name)}</h3>${badge(online(n)?'up':'unknown',online(n)?n.report.arch:'Нет связи')}</div>${agentLine(n)}</div>`).join('')||empty('Нет подключённых агентов.')}</div>`
}
function agentUpdateDialog(nodes){
 if(!nodes.length)return
 const ssh=nodes.length===1&&nodes[0].agent.method==='ssh'
 if(ssh){addNode(nodes[0]);return}
 const items=nodes.map(n=>({id:n.id,version:n.agent.target}))
 modal(nodes.length===1?'Обновить агента':'Обновить агентов',`
 ${nodes.map(n=>`<div class="card row"><b>${esc(n.name)}</b><span>${esc(n.report.version)} → ${esc(n.agent.target)}</span></div>`).join('')}
 <p>Панель и агент проверят подпись сборки. На каждом выбранном сервере перезапустится только служба агента. Настройки и история сохранятся.</p>
 <small>При сбое запуска агент вернётся к предыдущей версии.</small>`,'Подтвердить обновление',async()=>{
 const failed=[]
 for (const item of items) {
  try{await api('updateAgent',item)}catch(e){failed.push(e.message)}
 }
 if(failed.length===items.length)throw Error(failed[0])
 return st.demo?'Демонстрация обновления завершена':failed.length?'Принято '+(items.length-failed.length)+' из '+items.length+'. '+failed[0]:'Обновление запрошено. Статус виден в карточке VPS.'
 })
}
function nodes(){
 return st.nodes.length?`<div class="grid">${st.nodes.map(n=>{
 const r=n.report,yes=online(n)
 return `<div class="card"><div class="row"><h2>${esc(n.name)}</h2>${badge(yes?'up':n.last?'down':'unknown',yes?'На связи':n.last?'Нет связи':'Ждём подключения')}</div><p class="sub">${esc(r.arch)} · ${ago(n.last)}</p>
 ${n.last?`<div class="nums rule"><div>CPU <b>${num(r.cpu)}%</b>${bar(r.cpu)}</div><div>Память <b>${num(ram(r))}%</b>${bar(ram(r),'pink')}</div>
 <div>Приём <b>${size(r.rxRate)}/с</b></div><div>Передача <b>${size(r.txRate)}/с</b></div></div>${chart(n.history)}`:''}
 ${agentLine(n)}
 <div class="actions rule">${btn('node','Подробнее','','',n.id)}${btn('editNode','Изменить','ghost','',n.id)}${yes&&!n.agent?.busy&&r.allowReboot?btn('reboot','Перезагрузка','danger','',n.id):''}</div></div>`
 }).join('')}</div>`:empty('Подключите первый VPS через SSH или установочной командой.')
}
const primaryPages=['home','services','nodes','groups']
function nav(keys){
 const mobileIcon={home:'house',groups:'layers'}
 return keys.map(k=>`<a href="#${k}"${active===k?' class="sel" aria-current="page"':''}>${ico(pageIcon(k))}${mobileIcon[k]?`<span class="mobileIcons">${ico(mobileIcon[k])}</span>`:''}${pages[k]}</a>`).join('')
}
function moreLinks(){
 const extra=Object.keys(pages).filter(k=>!primaryPages.includes(k))
 return `<nav class="navset" aria-label="Дополнительные разделы">${nav(extra)}<a href="#public"><span class="mobileIcons">${ico('globe')}</span>${ico('open')}Статус сети</a></nav>`
}
const narrow=matchMedia('(max-width:980px)')
function closeMore(focus=false){
 const menu=$('#moreMenu')
 if(!menu||menu.hidden)return
 menu.hidden=true
 menu.style.translate=''
 const trigger=$('[data-action=menu]')
 trigger.setAttribute('aria-expanded','false')
 if(focus)trigger.focus()
}
function toggleMore(trigger){
 const menu=$('#moreMenu')
 if(!menu.hidden){closeMore(true);return}
 menu.hidden=false
 menu.scrollTop=0
 trigger.setAttribute('aria-expanded','true')
 if(narrow.matches)$('.menuShade').addEventListener('touchend',dismissSheet,{passive:false})
 else menu.querySelector('a').focus({preventScroll:true})
}
// A tap immediately after a swipe can end without a synthesized click.
function dismissSheet(e){
 e.preventDefault()
 closeMore(true)
}
narrow.addEventListener('change',()=>closeMore())
document.addEventListener('pointerdown',e=>{
 const grip=e.target.closest('.grip')
 if(!grip||!e.isPrimary||e.button!==0)return
 const menu=grip.closest('#moreMenu'),start=e.clientY
 grip.setPointerCapture(e.pointerId)
 grip.onpointermove=ev=>{
  const distance=Math.max(0,ev.clientY-start)
  menu.style.translate='0 '+Math.min(distance,menu.offsetHeight)+'px'
 }
 grip.onlostpointercapture=()=>{
  grip.onpointermove=grip.onpointerup=grip.onlostpointercapture=null
  menu.style.translate=''
 }
 grip.onpointerup=ev=>{if(ev.clientY-start>44)closeMore(true)}
})
document.addEventListener('keydown',e=>{if(e.key==='Escape')closeMore(true)})
document.addEventListener('focusin',e=>{if(!e.target.closest('.navWrap'))closeMore()})
const opLabels={reboot:'Перезагрузить VPS',start:'Запустить',stop:'Остановить',restart:'Перезапустить'}
const groupList=()=>list(st.groups)
const targets=n=>[...list(n.units).map(x=>'systemd:'+x),...list(n.containers).map(x=>'docker:'+x)]
const optionsFor=kind=>kind==='groups'?groupList().map(g=>({id:g.ID,name:g.Name})):st[kind]
const checkedRows=(items,selected=[])=>items.map(v=>box('item_'+v.id,esc(v.name),list(selected).includes(v.id))).join('')
const selectedRows=(items,d)=>items.filter(v=>d['item_'+v.id]).map(v=>v.id)
function groupView(){
 const b=st.batch
 const progress=b?`<div class="card block"><h2>${b.Done?'Последняя операция':'Выполняется'}</h2><p style="white-space:pre-line">${esc(b.Status)}</p>${b.Steps.map(s=>`<div class="row item"><b>${esc(s.Name)} ${esc(s.Target)}</b><small>${esc(s.Detail||({queued:'В очереди',running:'Запуск',skipped:'Пропущено',ok:'Готово',failed:'Ошибка'})[s.State])}</small></div>`).join('')}</div>`:''
 const cards=groupList().map(g=>{
 const nodes=st.nodes.filter(n=>list(g.Nodes).includes(n.id)),services=st.services.filter(s=>list(g.Services).includes(s.id))
 return `<details class="card collection" data-group="${g.ID}" ${collapsed.has(g.ID)?'':'open'}>
 <summary><b>${esc(g.Name)}</b> <small>VPS · ${nodes.length} &nbsp; Сервисы · ${services.length}</small></summary>
 <p class="low">${g.Width===1?'Последовательно':g.Width?'По '+g.Width+' за раз':'Одновременно'} · ${g.Continue?'Продолжить':'Остановить'} при ошибке</p>
 ${nodes.map(n=>`<div class="row item">${btn('node',n.name+(n.id===st.panelNode?' · Панель':''),'ghost','server',n.id)}${badge(online(n)?'up':'down',online(n)?'На связи':'Нет связи')}</div>`).join('')}
 ${services.map(s=>`<div class="row item">${btn('service',s.name,'ghost','pulse',s.id)}<small>${esc(st.bindings?.[s.id]?.Target||'Без привязки')}</small></div>`).join('')}
 <div class="actions rule">${nodes.length?btn('rebootGroup','Перезагрузить VPS','danger','',g.ID):''}${admin()&&services.length?btn('restartGroup','Перезапустить сервисы','','',g.ID):''}${admin()?btn('collection','Изменить','ghost','prefs',g.ID)+btn('dropGroup','Удалить','ghost','',g.ID):''}</div></details>`
 }).join('')
 return progress+'<div class="actions rule">'+btn('multi','Выбрать группы')+btn('someNodes','Выбрать VPS')+'</div><br>'+(cards||empty('Создайте общую группу серверов и сервисов.'))
}
const collapsed=new Set()
document.addEventListener('toggle',e=>{const id=e.target.dataset?.group;if(id){if(e.target.open)collapsed.delete(id);else collapsed.add(id)}},true)
function groupForm(id){
 const g=groupList().find(v=>v.ID===id)||{}
 modal('Группа',field('name','Название',g.Name||'','text','required')+field('width','VPS за раз · 1 последовательно, 0 все сразу',g.Width??1,'number','min=0 max=100 required')+box('proceed','Продолжать остальные при ошибке',g.Continue)+'<h3>Серверы</h3>'+checkedRows(st.nodes,g.Nodes)+'<h3>Сервисы</h3>'+checkedRows(st.services,g.Services),'Сохранить',d=>{
 const nodes=selectedRows(st.nodes,d),services=selectedRows(st.services,d),all=[...nodes,...services]
 const overlap=groupList().filter(v=>v.ID!==id&&[...list(v.Nodes),...list(v.Services)].some(x=>all.includes(x)))
 if(overlap.length&&!confirm('Часть объектов уже входит в другие группы: '+overlap.map(v=>v.Name).join(', ')+'. Сохранить пересечение?'))return false
 return api('collection',{id,name:d.name,width:+d.width,continue:!!d.proceed,nodes,services,overlap:!!overlap.length})
 })
}
function sortForm(kind){
 const rows=optionsFor(kind)
 modal('Изменить порядок','<p>Перетащите строку или используйте стрелки.</p><div id="sortList">'+rows.map(v=>`<div draggable="true" class="row item" style="cursor:grab" data-key="${esc(v.id)}"><b>⠿ ${esc(v.name)}</b><div class="actions"><button type="button" aria-label="Выше" data-move="up">↑</button><button type="button" aria-label="Ниже" data-move="down">↓</button></div></div>`).join('')+'</div>','Сохранить',()=>api('order',{kind,order:[...root.children].map(v=>v.dataset.key)}))
 const root=$('#sortList')
 let src
 root.ondragstart=e=>{src=e.target.closest('[data-key]');e.dataTransfer.setData('text/plain',src.dataset.key)}
 root.ondragover=e=>e.preventDefault()
 root.ondrop=e=>{e.preventDefault();const dest=e.target.closest('[data-key]');if(dest&&src&&src!==dest){const r=dest.getBoundingClientRect();root.insertBefore(src,e.clientY<r.top+r.height/2?dest:dest.nextSibling)}}
 root.onclick=e=>{const dir=e.target.dataset.move,row=e.target.closest('[data-key]');if(dir==='up'&&row.previousElementSibling)root.insertBefore(row,row.previousElementSibling);if(dir==='down'&&row.nextElementSibling)root.insertBefore(row.nextElementSibling,row)}
}
function bindForm(s){
 const opts={'':'Без управления'},v=st.bindings?.[s.id]
 for(const n of st.nodes)for(const t of targets(n))opts[n.id+'|'+t]=n.name+' · '+t
 modal('Привязка · '+s.name,'<p>Выберите наблюдаемую службу или контейнер из настроек VPS. Доступ разрешается локально на VPS.</p>'+select('target','Объект управления',opts,v?v.Node+'|'+v.Target:''),'Сохранить',d=>{const [node,target]=d.target.split('|');return api('bind',{id:s.id,node,target,remove:!d.target})})
}
async function planBatch(data){
 const {ticket,plan:p}=await api('batch',data)
 modal(opLabels[p.Op],`<p>${esc(p.Name)} · ${p.Width?'по '+p.Width:'одновременно'} · ${p.Continue?'продолжить':'остановить'} при ошибке</p>${p.Steps.map(v=>`<div class="item"><b>${esc(v.Name)}</b> ${esc(v.Target)} ${v.Panel?' · Управляющая панель, последняя':''}${v.Pause>0?' · Пауза ещё '+Math.floor(v.Pause/60)+':'+String(v.Pause%60).padStart(2,'0'):''}</div>`).join('')}<p>Подтвердите за 60 секунд. Возможен перерыв в работе.</p>`,'Подтвердить',async()=>{await api('confirm',{ticket});location.hash='groups';return 'Операция запущена'})
}
function controlForm(n){
 const opts=Object.fromEntries(targets(n).map(t=>[t,t]))
 if(!n.report.control||!targets(n).length){modal(n.name,'<p>Добавьте наблюдаемые службы в настройках VPS и разрешите управление на сервере командой zefir-agent --control-allow с точными именами разрешённых целей.</p>');return}
 modal(n.name,select('target','Служба или контейнер',opts,'')+select('op','Действие',{restart:'Перезапустить',start:'Запустить',stop:'Остановить'},'restart'),'Продолжить',async d=>{await planBatch({op:d.op,targets:[{node:n.id,target:d.target}]});return false})
}
function multiForm(groups){
 const items=groups?optionsFor('groups'):st.nodes
 modal(groups?'Выбрать группы':'Выбрать VPS',(groups&&admin()?select('op','Действие',{reboot:'Перезагрузить VPS',restart:'Перезапустить сервисы'},'reboot'):'')+checkedRows(items)+(groups?'<p>Совпадения учитываются один раз. Применяются самые строгие правила выбранных групп.</p>':field('width','VPS за раз · 0 все сразу',1,'number','min=0 max=100 required')+box('proceed','Продолжать при ошибке',false)),'Продолжить',async d=>{await planBatch({op:d.op||'reboot',[groups?'groups':'nodes']:selectedRows(items,d),width:+d.width||0,continue:!!d.proceed});return false})
}
function panel(){
 const head=(admin()&&['nodes','services','groups'].includes(active)?btn('order','Порядок','','',active):'')+(active==='groups'?(admin()?btn('collection','Создать группу','primary','add'):''):active==='services'?btn('import','Импорт','','import')+btn('addService','Сервис','primary','add'):active==='nodes'?btn('addNode','Подключить VPS','primary','add'):btn('refresh','Обновить','ghost','versions'))
 const body={groups:groupView,home:overview,services:()=>`<div class="row card" style="margin-bottom:18px"><div><b>Globalping · ${estimate()} тестов/ч по плану</b><div class="sub">${st.quota.used} из ${st.settings.budget} за час · Остаток API ${st.quota.remaining<0?'неизвестен':st.quota.remaining}</div></div>${btn('prefs','Лимиты','ghost','prefs')}</div>${cards(st.services,true)}`,nodes,people,prefs,history:journal,versions}
 const heading=active==='home'?'':`<div class="top"><div><h1>${pages[active]}</h1>${active==='services'?'<p class="low">Сетевые проверки без авторизации в прокси</p>':''}</div><div class="actions">${head}</div></div>`
 return `<main class="page-${active}">${masthead()}${heading}${body[active]()}</main>`
}
function profileMenu(){
 return `<div class="row"><div><b>${admin()?'Владелец':'Администратор'}</b><p class="sub">Telegram ID ${st.user}</p></div><small>Zefir Hub ${esc(st.version)}</small></div>${btn('logout','Выйти','ghost','exit')}`
}

function people(){
 return `<div class="split"><div class="card block"><h2>Пользователи Telegram</h2>${[st.owner,...st.admins].map(u=>`<div class="row item"><div><b>${u}</b><p class="sub">${u===st.owner?'Владелец':'Администратор'} · ${esc(st.contacts?.[u]||'Доставка не проверена')}</p></div><div class="actions">${admin()||u===st.user?btn('test','Тест','','',u):''}${admin()&&u!==st.owner?btn('revoke','Отозвать','danger','',u):''}</div></div>`).join('')}${admin()?btn('grant','Назначить администратора','primary','add'):''}</div>
 <div class="card block"><h2>Разрешённая группа</h2><p class="mono">${st.settings.group||'Группа не задана'}</p><p class="low">Получите ID командой /chatid в группе. Бот отправит его владельцу лично. Перезагрузка доступна всем администраторам панели для любого VPS.</p>${admin()?btn('group','Изменить группу'):''}</div></div>`
}
function prefs(){
 const a=st.settings,q=st.quota
 return `<div class="split"><form id="settings" class="card form"><h2>Расписание и история</h2><div class="fields">
 ${field('interval','Отчёт агента, сек.',a.interval,'number','min=5 max=3600 required')}
 ${field('detail','Запись на график, сек.',a.detail,'number','min=5 max=86400 required')}
 ${field('days','Хранение истории, дней',a.days,'number','min=1 max=365 required')}
 ${field('budget','Тестов Globalping в час',a.budget,'number','min=0 max=100000 required '+(admin()?'':'disabled'))}
 ${field('xrayParallel','Одновременных проверок Xray-core',a.xrayParallel||1,'number','min=1 max=4 required '+(admin()?'':'disabled'),'full')}
 <small class="full">От 1 до 4. Для небольшого VPS оставьте 1. Все исходящие используют один проверочный процесс.</small></div>
 ${admin()?box('allowPaid','Разрешить расход платных кредитов в пределах бюджета',a.allowPaid):''}
 <p class="low">Частота проверок и страны выбираются отдельно в карточке сервиса. При сокращении срока хранения старая история будет удалена.</p><div><button class="primary">Сохранить</button></div></form>
 <div class="block">${admin()?`<div class="card block"><h2>Интеграции</h2><div class="row"><b>3x-ui</b><small>${st.xuiConfigured?'Настроено':'Не настроено'} · Только чтение</small></div><p class="sub">Получать исходящие VLESS REALITY через API для проверки сервисов.</p><div>${btn('xui','Настроить 3x-ui','','prefs')}</div></div>`:''}<div class="card block"><h2>Globalping</h2><div class="row"><span>Расход панели</span><b>${q.used} / ${a.budget}</b></div>${bar(100*q.used/(a.budget||1))}
 <div class="row">План на час <b class="${estimate()>a.budget?'pink':''}">${estimate()}</b></div>
 <div class="row">Остаток квоты API <b>${q.remaining<0?'—':q.remaining} / ${q.limit}</b></div><div class="row">Кредиты <b>${q.credits<0?'—':q.credits}</b></div></div>
 <div class="card block"><h3>Оповещения в личные сообщения</h3><p class="low">CPU выше 90% или доступно меньше 10% памяти в течение 5 минут. На диске меньше 15% места, пропущено 3 отчёта, остановилась служба или контейнер.</p>${btn('people','Администраторы')}</div></div></div>`
}
function journal(){
 const events=a=>list(a).map(e=>`<div class="row item"><span class="wrap">${esc(e.text)}</span><small>${ts(e.at)}</small></div>`).join('')||'<p class="low">Записей пока нет</p>'
 return `<div class="block"><div class="card block"><h2>Активные инциденты</h2>${events(st.alerts)}</div><div class="card"><h2>События</h2>${events(st.audit)}</div></div>`
}
function versions(){
 const r=st.release
 return `<div class="grid"><div class="block card"><span class="eyebrow">Текущая версия</span><h2>Zefir Hub ${esc(st.version)}</h2><p>${esc(st.repo||'Репозиторий не настроен')}</p>
 <p class="low">Последняя проверка · ${ts(r.checked)}</p>${btn('versionsCheck','Проверить обновления','primary','versions')}
 <p>${esc(r.status)}</p>${r.latest?`<h3>Стабильный релиз ${esc(r.latest)}</h3><pre>${esc(r.info)}</pre>${admin()&&r.available?btn('update','Установить','','',r.latest):''}`:''}</div>
 <div class="card block"><h2>Возврат версии</h2><p class="low">Хранятся три предыдущие версии. Перед переключением создаётся копия базы.</p>
 ${list(r.previous).map(v=>`<div class="row"><b>${esc(v)}</b>${admin()?btn('rollback','Вернуть','','',v):''}</div>`).join('')||'<small>Предыдущих версий пока нет.</small>'}</div></div>${agentList()}`
}
async function xuiDialog(onSaved){
 if(!admin()||$('#xuiDialog'))return
 if(st.demo){notice('В демоверсии подключения отключены');return}
 const a=await api('xuiSettings')
 const win=document.createElement('dialog')
 win.id='xuiDialog'
 win.setAttribute('aria-labelledby','xuiTitle')
 win.innerHTML=`<div class="row"><h2 id="xuiTitle">Интеграции · 3x-ui</h2><button class="ghost" type="button" aria-label="Закрыть">${ico('close')}</button></div>
 <form class="form" autocomplete="off">
 ${field('url','Адрес 3x-ui с базовым путём',a.url,'url','required maxlength="2048" placeholder="https://panel.example.org:2053/path/" spellcheck="false"')}
 <small>Для локального подключения доступен HTTP через 127.0.0.1 или [::1]. Для остальных адресов нужен HTTPS.</small>
 ${field('token','API-токен 3x-ui','','password','maxlength="4096" autocomplete="new-password" spellcheck="false"')}
 <small id="tokenHelp"></small>
 <div class="hint">Zefir Hub только читает конфигурацию. Обычный токен 3x-ui имеет полные права. Указывайте только доверенный адрес.</div>
 <div class="actions"><button type="button" id="xuiTest">Проверить подключение</button>
 ${a.saved?'<button type="button" class="ghost" id="xuiReset">Сбросить</button>':''}</div>
 <div role="status" aria-live="polite"></div>
 <div class="actions"><button type="button" class="ghost" id="xuiCancel">Отмена</button><button type="submit" class="primary">Сохранить</button></div></form>`
 document.body.append(win)
 const f=win.querySelector('form'),{url,token}=f.elements,status=f.querySelector('[role=status]')
 const update=()=>{
 token.required=!a.hasToken||url.value.trim()!==a.url
 token.placeholder=token.required?'Вставьте токен без Bearer':'Токен задан'
 f.querySelector('#tokenHelp').textContent=token.required?'При смене адреса введите токен заново.':(a.saved?'Токен сохранён в Zefir Hub. ':'Токен задан в hub.env. ')+'Оставьте поле пустым, чтобы использовать его.'
 status.textContent=''
 }
 update()
 f.oninput=update
 let busy=false
 async function run(action){
 if(busy)return
 if(action==='xuiReset'){
 if(!confirm('Удалить сохранённое подключение и вернуться к настройкам hub.env? При их отсутствии проверки 3x-ui остановятся.'))return
 }else if(!f.reportValidity())return
 busy=true
 const data={revision:a.revision}
 if(action!=='xuiReset'){data.url=url.value.trim();data.token=token.value.trim()}
 for(const el of win.querySelectorAll('input,button'))el.disabled=true
 status.className='sub'
 status.textContent=action==='xuiReset'?'Сбрасываем настройки…':'Проверяем подключение…'
 try{
 const r=await api(action,data)
 if(action==='xuiTest'){
 status.className='mint'
 status.textContent='Подключение установлено. Совместимых исходящих '+r.compatible+' из '+r.total+'. '+(r.note||'')
 }else{
 win.close()
 notice(action==='xuiReset'?'Настройки 3x-ui сброшены':'Подключение 3x-ui сохранено')
 if(onSaved)onSaved()
 else await refresh()
 }
 }catch(e){status.className='pink';status.textContent=e.message}
 finally{busy=false;for(const el of win.querySelectorAll('input,button'))el.disabled=false}
 }
 f.onsubmit=e=>{e.preventDefault();run('xuiSave')}
 f.querySelector('#xuiTest').onclick=()=>run('xuiTest')
 if(a.saved)f.querySelector('#xuiReset').onclick=()=>run('xuiReset')
 win.querySelector('button').onclick=f.querySelector('#xuiCancel').onclick=()=>win.close()
 win.oncancel=e=>{if(busy)e.preventDefault()}
 win.onclose=()=>{token.value='';win.remove()}
 win.showModal()
}
function serviceForm(s={}){
 modal(s.id?'Изменить сервис':'Добавить сервис',`<div class="fields">
 ${field('name','Название',s.name,'text','required maxlength=80','full')}
 ${select('method','Проверка',{tcp:'Globalping · TCP',https:'Globalping · HTTPS',...(admin()?{xray:'Xray-core · VLESS REALITY'}:{})},s.method)}
 ${select('kind','Тип сервиса',kinds,s.kind)}
 ${select('source','Источник',{'3x-ui':'3x-ui · API (только чтение)',standalone:'Отдельный Xray-core'},s.source)}
 <label class="full">Исходящее<select name="outbound" required></select></label>
 <small class="full" id="sourceStatus" role="status"></small>
 <button type="button" class="full" id="setupXui">Настроить 3x-ui</button>
 <button type="button" class="ghost full" id="reloadOutbounds">Обновить список исходящих</button>
 ${field('host','Публичный домен или IP',s.host,'text','required placeholder="node.example.org"')}${field('port','Порт',s.port||443,'number','min=1 max=65535 required')}
 ${field('sni','Публичное имя TLS / SNI',s.sni,'text','','full')}
 ${field('interval','Интервал, мин.',s.interval||20,'number','min=1 max=1440 required')}${field('probes','Точек на регион',s.probes||3,'number','min=1 max=50 required')}
 ${field('regions','Страны и сети через запятую',list(s.regions).join(', ')||'RU','text','required','full')}
 <small id="networkHelp" class="full">RU — пользовательские сети РФ. Добавьте DE или FI для сравнения. Для конкретного оператора задайте RU+AS123. ASN сам по себе не подтверждает мобильную сеть.</small></div>
 ${box('public','Показать карточку на публичной странице',s.public)}
 ${box('paused','Приостановить автоматические проверки',s.paused)}
 <div class="hint" id="localHelp">С VPS панели отправляем HTTPS-запрос через выбранное исходящее на www.gstatic.com/generate_204. Расход Globalping не меняется. Для проверки самого VPS панели извне выберите Globalping.</div><div class="hint" id="gpHelp">Globalping публикует цель и параметры измерений. Отправляем адрес и порт, для HTTPS также публичное имя и путь /. Проверяем только сетевую доступность.<p id="cost"></p></div>`,'Сохранить',async d=>{
 if(d.method==='xray'&&!d.outbound)throw Error('Выберите доступное исходящее')
 await api('saveService',{...d,id:s.id,port:+d.port||0,probes:+d.probes||0,interval:+d.interval,regions:split(d.regions||''),public:!!d.public,paused:!!d.paused})
 location.hash='services'
 })
 const f=dlg.querySelector('form')
 const {method,source,outbound}=f.elements
 let sources
 const status=f.querySelector('#sourceStatus')
 function showTags(){
 const current=sources.find(x=>x.id===source.value)
 outbound.replaceChildren(new Option('Выберите исходящее',''))
 for(const tag of current.tags)outbound.add(new Option(tag,tag,false,source.value===s.source&&s.outbound===tag))
 status.textContent=current.note||(source.value==='3x-ui'?'API 3x-ui · доступно '+current.tags.length+' из '+(current.total??current.tags.length)+' исходящих. Только чтение.':'Используем локальную конфигурацию Xray-core.')
 if(s.source===source.value&&s.outbound&&!outbound.value)status.textContent+=' Сохранённое исходящее недоступно.'
 }
 const setup=f.querySelector('#setupXui')
 const toggleSetup=()=>{setup.style.display=method.value==='xray'&&source.value==='3x-ui'?'':'none'}
 source.onchange=()=>{toggleSetup();if(sources)showTags()}
 setup.onclick=()=>xuiDialog(()=>{sources=null;mode()}).catch(fail)
 const reload=f.querySelector('#reloadOutbounds')
 reload.onclick=()=>{sources=null;mode()}
 async function mode(){
 const local=method.value==='xray'
 toggleSetup()
 for(const key of ['source','outbound','kind','host','port','sni','regions','probes']){
 const el=f.elements[key]
 el.disabled=local!==['source','outbound'].includes(key)
 el.closest('label').style.display=el.disabled?'none':''
 }
 for(const id of ['localHelp','sourceStatus','reloadOutbounds','networkHelp','gpHelp'])f.querySelector('#'+id).style.display=local===['localHelp','sourceStatus','reloadOutbounds'].includes(id)?'':'none'
 calc()
 if(!local||sources||reload.disabled)return
 reload.disabled=setup.disabled=true
 outbound.replaceChildren()
 status.textContent='Запрашиваем исходящие через API 3x-ui и проверяем отдельный Xray-core…'
 try{
 sources=await api('xraySources')
 showTags()
 }catch(e){status.textContent=st.demo?'В демоверсии поиск на сервере выключен.':e.message}finally{reload.disabled=setup.disabled=false}
 }
 method.onchange=mode
 function calc(){
 if(method.value==='xray')return
 const d=Object.fromEntries(new FormData(f)),value=estimate()-(s.id?cost(s):0)+cost({...d,regions:split(d.regions)})
 $('#cost').textContent='Всего '+value+' тестов/ч при бюджете '+st.settings.budget+(value>st.settings.budget?' · Лимит будет превышен':'')
 $('#cost').className=value>st.settings.budget?'pink':'mint'
 }
 f.oninput=calc
 f.elements.kind.onchange=e=>{if(e.target.value==='web')f.elements.method.value='https';if(['mt','mt-dd'].includes(e.target.value))f.elements.method.value='tcp'}
 mode()
}
const split=str=>str.split(/[,;\n]+/).map(x=>x.trim()).filter(Boolean)
function importDialog(){
 modal('Импорт сервисов',`<label>Ссылка, список или содержимое подписки<textarea name="text" rows="6" required placeholder="vless://… или https://t.me/proxy?…"></textarea></label><p class="low">Ссылки разбираются на вашей панели. В базе останутся только настройки сетевой проверки. Ссылка подписки по HTTPS загружается один раз.</p>`,'Предпросмотр',async d=>{
 const res=await api('import',d)
 const items=list(res.items)
 modal('Предпросмотр импорта',`<p class="hint">Проверьте поля для Globalping. Все добавленные сервисы будут скрыты с публичной страницы. Пропущено · ${list(res.skipped).length}</p>
 ${items.map((s,i)=>box('i'+i,esc(s.name+' · '+s.kind+' · '+s.method+' '+s.host+':'+s.port+' '+(s.method==='https'?(s.sni||s.host)+' /':'')+' · '+s.regions.join(', ')+' · '+cost(s)+' тестов/ч'),true)).join('')}
 <small>План после импорта всех · ${estimate()+items.reduce((a,s)=>a+cost(s),0)} из ${st.settings.budget} тестов/ч</small><p>${list(res.skipped).map(esc).join('<br>')}</p>`,items.length?'Добавить выбранные':'',async v=>{
 await api('addMany',{items:items.filter((x,i)=>v['i'+i])});location.hash='services'
 })
 return false
 })
}
function addNode(existing=null){
 modal(existing?'Обновить агента через SSH':'Подключить VPS',`${existing?`<div class="card"><b>${esc(existing.name)}</b><p>${esc(existing.report.version)} → ${esc(existing.agent.target)}</p></div><p>Для перехода с v0.1.0 нужен SSH. Панель проверит ID агента и сохранит настройки. Последующие обновления пройдут по HTTPS без пароля и ключа.</p>`:'<p class="low">Debian или Ubuntu · amd64 / arm64. Агент будет отправлять метрики по HTTPS и не откроет входящих портов.</p>'}
 ${existing?'':field('name','Название VPS','','text','placeholder="Например, Хельсинки" required maxlength=60')}
 ${select('mode','Способ установки',existing?{password:'SSH · пароль root',key:'SSH · приватный ключ'}:admin()?{password:'SSH · пароль root',key:'SSH · приватный ключ',manual:'Вручную · команда curl'}:{manual:'Вручную · команда curl'})}
 <div id="sshFields" class="fields">${field('host','Адрес VPS','','text','placeholder="vps.example.org"')}${field('port','Порт SSH',22,'number','min=1 max=65535')}${field('username','Пользователь SSH','root','text','','full')}</div>
 ${existing?'':box('allowReboot','Разрешить штатную перезагрузку ОС через агента',false)}
 <p class="hint">При установке по SSH сначала сверяем отпечаток ключа сервера. Пароль или приватный ключ понадобятся только для установки.</p>`,'Продолжить',async d=>{
 if(d.mode==='manual'){
 const r=await api('newNode',{name:d.name})
 modal('Регистрация агента',`<p>Запустите команду от root на VPS и введите одноразовый код в терминале.</p><textarea readonly rows="4">${esc(r.command+(d.allowReboot?' --allow-reboot':''))}</textarea><p>Код действует 15 минут</p><div class="card mono">${esc(r.code)}</div>${btn('close','Готово','primary')}`);refresh();return false
 }
 const req={name:d.name,host:d.host,port:+d.port,username:d.mode==='password'?'root':d.username,allowReboot:!!d.allowReboot}
 const r=await api('fingerprint',req)
 modal('Вход по SSH',`<div class="block card"><b>${esc(req.username)}@${esc(req.host)} · ${req.port}</b><code>${esc(r.fingerprint)}</code><small>Сравните этот SHA256 с отпечатком сервера в консоли хостинга.</small></div>
 <label class="box"><input type="checkbox" required>Я сверил отпечаток VPS</label>
 ${d.mode==='password'?field('password','Пароль root','','password','required autocomplete="new-password"'):`<label>Приватный SSH-ключ<textarea class="mono" spellcheck="false" name="privateKey" rows="5" required></textarea></label><label>Прочитать файл ключа<input type="file" id="keyFile"></label>${field('passphrase','Пароль ключа, если есть','','password','autocomplete="new-password"')}<small>Для пользователя, отличного от root, требуется sudo без запроса пароля.</small>`}
 <small>Данные входа передаются только панели по HTTPS. В журнал и базу они не записываются.</small>`,existing?'Подтвердить обновление':'Установить агента',async creds=>{
 if(existing){
 const result=await api('updateAgent',{...req,...creds,fingerprint:r.fingerprint,id:existing.id,version:existing.agent.target})
 return result.status
 }
 await api('install',{...req,...creds,fingerprint:r.fingerprint});location.hash='nodes';return 'Агент установлен'
 })
 if($('#keyFile'))$('#keyFile').onchange=async e=>{const f=e.target.files[0];if(f&&f.size<65536)dlg.querySelector('[name=privateKey]').value=await f.text()}
 return false
 })
 const mode=dlg.querySelector('[name=mode]'),group=$('#sshFields')
 mode.onchange=()=>{group.style.display=mode.value==='manual'?'none':'grid';group.lastElementChild.style.display=mode.value==='key'?'grid':'none';group.querySelector('[name=host]').required=mode.value!=='manual'}
 mode.onchange()
}
function nodeDialog(n){
 const r=n.report
 const pair=(k,v)=>`<div><small>${esc(k)}</small><b>${esc(v)}</b></div>`
 modal(n.name,`<div class="row">${badge(online(n)?'up':'unknown',ago(n.last))}<small>${esc(r.version)} · ${esc(r.arch)}</small></div>
 ${agentLine(n)}
 <div class="nums">${pair('CPU',num(r.cpu)+'%')}${pair('Загрузка за 1 / 5 / 15 мин',[r.load1,r.load5,r.load15].map(num).join(' / '))}
 ${pair('Память',size(r.memTotal-r.memAvail)+' / '+size(r.memTotal))}${pair('Swap',size(r.swapTotal-r.swapFree)+' / '+size(r.swapTotal))}
 ${pair('Время работы',num(Math.floor(r.uptime/3600))+' ч')}${pair('Соединения',r.connections)}
 ${pair('RTT до панели',r.latencyMs==null?'—':num(r.latencyMs)+' мс')}${pair('Повторы TCP до панели',r.lossPct==null?'—':num(r.lossPct)+'%')}
 ${pair('Трафик за период',size(n.used))}${pair('Остаток',n.limitGB?size(Math.max(0,n.limitGB*2**30-n.used)):'Без лимита')}</div>
 <div class="fields">${select('metric','График',{cpu:'CPU, %',ram:'Память, %',rx:'Приём, Б/с',tx:'Передача, Б/с'},'cpu')}${select('hours','Период',{1:'Час',24:'Сутки',168:'Неделя',720:'30 суток',[st.settings.days*24]:'Вся история'},'24')}</div>
 <div id="plot">${chart(n.history)}</div>
 ${list(r.disks).map(d=>`<div class="card"><b>${esc(d.mount)}</b> · ${size(d.free)} свободно из ${size(d.total)}${bar(100*(1-d.free/(d.total||1)))}<p class="sub">inode · ${num(d.inodesFree)} из ${num(d.inodes)} свободно · Занятость ${d.busy<0?'—':num(d.busy)+'%'}</p></div>`).join('')}
 ${list(r.services).map(s=>`<div class="row"><b>${esc(s.name)}</b>${badge(s.state==='running'?'up':s.state==='stopped'?'down':'unknown',s.state)}<small>CPU ${s.cpu<0?'—':num(s.cpu)+'%'} · ${size(s.memory)}</small></div>`).join('')}
 <div class="actions">${btn('editNode','Настроить','','prefs',n.id)}${admin()?btn('control','Управление службами','','',n.id):''}${!n.agent?.busy&&r.allowReboot?btn('reboot','Перезагрузить','danger','',n.id):''}${n.agent?.busy?'':btn('deleteNode','Отключить','ghost','',n.id)}</div>`)
 const f=dlg.querySelector('form'), plot=$('#plot')
 f.onchange=async()=>{try{const p=await api('history',{id:n.id,hours:+f.elements.hours.value});plot.innerHTML=chart(p.points?.length?p.points:n.history,f.elements.metric.value)}catch(e){fail(e)}}
 f.onchange()
}
async function action(a,id){
 if(['services','nodes','prefs','people','home'].includes(a)){dlg.close();location.hash=a;return}
 if(a==='close'){dlg.close();return}
 if(a==='refresh'){await refresh();notice('Обновлено');return}
 if(a==='demo'){await api('auth',{demo:true});location.hash='home';await refresh(true);return}
 if(a==='logout'){await api('logout');st=null;dlg.close();location.hash='public';await refresh();return}
 if(a==='login'){
 const t=pub.bot
 modal('Вход через Telegram',`<p>Откройте личный чат с ботом и отправьте /login. Одноразовая ссылка действует 60 секунд.</p>${t&&/^[a-zA-Z0-9_]+$/.test(t)?`<a class="btn primary" href="https://t.me/${t}?start=login" rel="noreferrer">Открыть бота</a>`:''}`);return
 }
 const s=idOf('services',id),n=idOf('nodes',id)
 switch(a){
 case 'xui':await xuiDialog();break
 case 'collection':groupForm(id);break
 case 'order':sortForm(id);break
 case 'bind':bindForm(s);break
 case 'control':controlForm(n);break
 case 'restartService':await planBatch({op:'restart',services:[id]});break
 case 'rebootGroup':case 'restartGroup':await planBatch({op:a==='rebootGroup'?'reboot':'restart',groups:[id]});break
 case 'multi':case 'someNodes':multiForm(a==='multi');break
 case 'dropGroup':modal('Удалить группу?','Серверы и сервисы сохранятся.','Удалить',()=>api('collection',{id,remove:true}));break
 case 'profile':modal('Профиль',profileMenu());break
 case 'addService':case 'editService':serviceForm(s);break
 case 'import':importDialog();break
 case 'service':
 modal(s.name,`<div><code>${esc(s.host)}:${s.port} ${esc(s.sni)}</code><p class="low">${esc(kinds[s.kind])} · ${esc(checkLabel(s))}${s.method==='xray'?' · '+esc(s.source==='3x-ui'?'3x-ui':'Отдельный Xray')+' · '+esc(s.outbound||''):''} каждые ${s.interval} мин · ${ts(s.last)}</p></div>
 ${list(s.results).map(r=>`<div class="card block"><div class="row"><b>${esc(r.region)} · ${r.ok} из ${r.total}</b>${badge(r.state)}</div><p>${esc(r.note||'')} ${r.tls?esc(r.tls)+' · доверенных сертификатов '+r.trusted+' · '+esc(r.expires):''}</p></div>`).join('')}
 <div id="serviceChart">${chart(s.history,'ms')}</div>
 <div class="actions">${btn('check','Проверить','primary','',id)}${admin()||s.method!=='xray'?btn('editService','Изменить','','',id):''}${admin()?btn('bind','Привязка','','',id)+(st.bindings?.[id]?btn('restartService','Перезапустить','danger','',id):''):''}${admin()||s.method!=='xray'?btn('deleteService','Удалить','danger','',id):''}</div>`)
 {const el=$('#serviceChart'),q=await api('history',{id});el.innerHTML='<small>Отклик за период хранения, мс</small>'+chart(q.points,'ms')}
 break
 case 'check':await api('check',{id});dlg.close();notice('Проверка запущена');await refresh();break
 case 'deleteService':case 'deleteNode':
 modal(s?'Удаление сервиса':'Отключение агента',`<p>Будут удалены настройки и история «${esc((s||n).name)}». ${n?'Доступ агента будет отозван. Служба останется на VPS.':''}</p>`,'Подтвердить',()=>api(a,{id}));break
 case 'addNode':addNode();break
 case 'agentUpdate':agentUpdateDialog([n]);break
 case 'agentBatch':agentUpdateDialog(readyAgents());break
 case 'node':nodeDialog(n);break
 case 'editNode':
 modal('Настройки VPS',`${field('name','Название',n.name,'text','required')}
 <div class="fields">${field('limitGB','Лимит, ГиБ (0 без лимита)',n.limitGB,'number','min=0 step=any required')}${field('day','Начало месяца по UTC',n.day,'number','min=1 max=28 required')}</div>
 ${field('units','Службы systemd через запятую',list(n.units).join(', '),'text','placeholder="nginx.service"')}
 ${field('containers','Контейнеры Docker через запятую',list(n.containers).join(', '))}`,'Сохранить',d=>api('node',{id,...d,units:split(d.units),containers:split(d.containers),day:+d.day,limitGB:+d.limitGB}))
 break
 case 'reboot':{
 const t=await api('reboot',{id})
 modal('Перезагрузка VPS',`<p>Сервер <b>${esc(n.name)}</b> будет полностью перезагружен. Сервисы прервут работу. Подтвердите за 60 секунд. Блокировка повтора действует 5 минут.</p><p class="low">${esc([...list(n.units),...list(n.containers)].join(', '))}</p>`,'Перезагрузить',async()=>{const r=await api('confirm',{ticket:t.ticket});return r.status})
 break}
 case 'grant':modal('Назначить администратора',field('user','Числовой Telegram ID','','number','min=1 required')+'<p>Администратор сможет управлять всеми VPS и перезагружать их.</p>','Назначить',d=>api('admin',{user:+d.user}));break
 case 'revoke':modal('Отозвать права','Завершить сеансы пользователя '+esc(id)+' и закрыть доступ ко всем VPS?','Отозвать',()=>api('admin',{user:+id,remove:true}));break
 case 'test':await api('test',{user:+id});notice('Тест отправлен');refresh();break
 case 'group':modal('Разрешённая группа',field('group','ID группы. 0 отключает доступ',st.settings.group,'number','required max=0'),'Сохранить',d=>api('settings',{group:+d.group}));break
 case 'versionsCheck':await api('versions');refresh();break
 case 'rollback':case 'update':modal('Переключение версии','Установить '+esc(id)+'? Панель и бот на короткое время перезапустятся.','Подтвердить',async()=>{const r=await api(a,{version:id});return r.status});break
 }
}
document.addEventListener('click',e=>{
 const el=e.target.closest('button[data-action]')
 if(el?.dataset.action==='menu'){toggleMore(el);return}
 if(e.target.closest('#moreMenu')&&!e.target.closest('a,button'))return
 closeMore(e.target.matches('.menuShade')||el?.dataset.action==='profile'&&narrow.matches)
 if(e.target.closest('a[href^="#"]'))dlg.close()
 if(!el||el.disabled)return
 el.disabled=true
 action(el.dataset.action,el.dataset.id).catch(fail).finally(()=>el.disabled=false)
})
document.addEventListener('submit',async e=>{
 if(e.target.id!=='settings')return
 e.preventDefault()
 const d=Object.fromEntries(new FormData(e.target))
 if(+d.days<st.settings.days&&!confirm('История за пределами нового срока будет удалена. Продолжить?'))return
 try{
 await api('settings',{days:+d.days,detail:+d.detail,interval:+d.interval,...admin()?{xrayParallel:+d.xrayParallel,budget:+d.budget,allowPaid:!!d.allowPaid}:{}})
 notice('Настройки сохранены');refresh()
 }catch(err){fail(err)}
})
async function refresh(force=false){
 const run=++refreshId
 try{
 if(force||st){
 const v=await api('state');if(run!==refreshId)return;st=v
 }
 if(!st||location.hash==='#public'){
 const v=await api('public');if(run!==refreshId)return;pub=v
 app.innerHTML=publicPage()
 }else{
 active=location.hash.slice(1)
 if(!Object.hasOwn(pages,active))active='home'
 app.innerHTML=panel()
 }
 }catch(e){if(run===refreshId)throw e}
}
window.addEventListener('hashchange',()=>{dlg.close();refresh().catch(fail);window.scrollTo(0,0)})
async function init(){
 const hash=location.hash.slice(1).replace(/^(nodes|services)\?/,'$1&'),query=new URLSearchParams(hash),initData=query.get('tgWebAppData'),code=query.get('login')
 if(code||initData){
 const page=hash.split('&')[0]
 history.replaceState(null,'','/#'+(Object.hasOwn(pages,page)?page:'home'))
 try{await api('auth',{code,initData})}catch(e){notice(e.message)}
 if(initData){
 window.TelegramWebviewProxy?.postEvent('web_app_ready','{}')
 if(parent!==window)parent.postMessage(JSON.stringify({eventType:'web_app_ready',eventData:{}}),'https://web.telegram.org')
 }
 }
 const resp=await fetch('/api/action/state',{method:'POST',headers:{'Content-Type':'application/json','X-Zefir':'1'},body:'{}'})
 if(resp.ok)st=await resp.json()
 if(location.hash!=='#public'&&!st){pub=await api('public');if(pub.demo&&!code&&!initData){await api('auth',{demo:true});return refresh(true)}}
 return refresh()
}
init().catch(e=>{app.innerHTML='<main><h1>Не удалось загрузить панель</h1><p>'+esc(e.message)+'</p><a class="btn" href="/">Повторить</a></main>'})
setInterval(()=>{if(!document.hidden&&!dlg.open&&!$('#moreMenu:not([hidden])')&&active!=='prefs'&&!document.querySelector('button:disabled'))refresh().catch(()=>notice('Нет соединения с панелью'))},12000)
setInterval(()=>{if(!document.hidden&&!dlg.open&&!$('#moreMenu:not([hidden])')&&st&&['versions','nodes'].includes(active)&&st.nodes.some(n=>n.agent?.busy))refresh().catch(()=>{})},2500)
