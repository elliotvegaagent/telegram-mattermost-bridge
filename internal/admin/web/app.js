'use strict';
const $ = id => document.getElementById(id);
let backends = [], editing = null, busy = false;
const platformName = type => type === 'rocketchat' ? 'Rocket.Chat' : 'Telegram';
const typeOf = route => route.type || 'telegram';
function message(id, text, error = false) { const el = $(id); el.textContent = text; el.classList.toggle('error', error); el.hidden = !text; }
async function api(path, body) {
 const response = await fetch(path, {method: body ? 'POST' : 'GET', headers: body ? {'Content-Type':'application/json','X-Bridge-Request':'1'} : {}, body:body ? JSON.stringify(body) : undefined, signal:AbortSignal.timeout(70000)});
 let result; try { result = await response.json(); } catch { throw new Error('Не удалось прочитать ответ. Обновите страницу.'); }
 if (!response.ok) throw new Error(result.error || 'Запрос не выполнен. Обновите список перед повтором.');
 return result;
}
function text(tag, value, cls) { const el=document.createElement(tag);el.textContent=value;if(cls)el.className=cls;return el; }
function render() {
 const list=$('routes');list.replaceChildren();$('backends').replaceChildren();
 let count=0; const search=$('search').value.toLocaleLowerCase();
 for (const b of backends) {
  const state=b.available ? (b.ready ? 'доступен' : 'переподключение') : 'недоступен';
  $('backends').append(text('span',`${b.name}: ${state}`,`state ${!b.available?'bad':!b.ready?'wait':''}`));
  for (const r of b.routes || []) {
   if ($('filter').value!=='all' && typeOf(r)!==$('filter').value) continue;
   if (![r.name,r.id,r.mm_channel_id,String(r.tg_chat_id||r.rc_room_id)].join(' ').toLocaleLowerCase().includes(search)) continue;
   count++;
   const row=document.createElement('tr');
   const name=document.createElement('td');name.append(text('span',r.name||r.id,'route-name'),text('span',b.name,'sub'));
   const mm=document.createElement('td');mm.dataset.title='Mattermost';mm.append(text('span',r.mm_channel_id,'id'));
   const peer=document.createElement('td');peer.dataset.title='Внешний чат';peer.append(text('span',platformName(typeOf(r)),'platform'),text('span',String(r.tg_chat_id||r.rc_room_id),'id'));
   if(typeOf(r)==='telegram')peer.append(text('span',r.mm_to_tg_author_mode==='hidden'?'Имя сотрудника скрыто':'Имя сотрудника передаётся','sub'));
   const action=document.createElement('td');const edit=text('button','Изменить','row-edit');edit.disabled=!b.available||busy;edit.setAttribute('aria-label',`Изменить связку ${r.name||r.id}`);edit.addEventListener('click',()=>openEditor(b,r));action.append(edit);
   row.append(name,mm,peer,action);list.append(row);
  }
 }
 if(!count){const row=document.createElement('tr');const cell=text('td',search?'Связки не найдены. Измените запрос.':'Нет доступных связок для выбранного фильтра.','empty');cell.colSpan=4;row.append(cell);list.append(row);}
 $('total').textContent=`Показано связок: ${count}. Каждый Mattermost-канал используется только в одной связке.`;
 $('add').disabled=busy||!backends.length||backends.some(b=>!b.available);
}
async function refresh(quiet=false) {
 $('refresh').disabled=true;
 try { backends=await api('/api/state');render();if(!quiet)message('notice',''); }
 catch(e){message('notice',e.message,true);}
 finally{$('refresh').disabled=false;}
}
function selected() {return backends.find(b=>b.id===$('backend').value);}
function setPlatform() {
 const type=editing?.route ? typeOf(editing.route) : (selected()?.platforms?.[0]||'telegram');
 $('peer-title').textContent=type==='telegram'?'ID Telegram-чата':'ID комнаты Rocket.Chat';
 $('peer-help').textContent=type==='telegram'?'Для группы — отрицательное число, например −1001234567890.':'Используйте ID комнаты, а не её название.';
 $('author-label').hidden=type!=='telegram';
}
function openEditor(backend,route) {
 editing={backend:backend?.id||'',route:route?{...route}:null,revision:backend?.revision};
 $('route-form').reset();$('backend').replaceChildren();
 for(const b of backends.filter(b=>b.available)){const o=text('option',b.name);o.value=b.id;$('backend').append(o);}
 if(backend)$('backend').value=backend.id;
 $('backend').disabled=!!route;
 $('name').value=route?.name||route?.id||'';$('mm-channel').value=route?.mm_channel_id||'';
 $('peer-channel').value=route?String(route.tg_chat_id||route.rc_room_id):'';$('author').value=route?.mm_to_tg_author_mode||'name';
 $('form-title').textContent=route?'Изменить связку':'Новая связка';$('editor').hidden=false;
 message('notice','');message('form-message','');$('remap-note').hidden=true;setPlatform();$('name').focus();
}
function payload() {
 if(!$('route-form').reportValidity())return null;
 const b=selected();if(!b)throw new Error('Выберите доступный мост.');
 const type=editing.route?typeOf(editing.route):b.platforms[0];
 const route={type,name:$('name').value.trim(),mm_channel_id:$('mm-channel').value.trim(),mm_to_tg_author_mode:type==='telegram'?$('author').value:'name'};
 const peer=$('peer-channel').value.trim();
 if(type==='telegram') {if(!/^-\d+$/.test(peer)||!Number.isSafeInteger(Number(peer)))throw new Error('ID Telegram-группы должен быть отрицательным целым числом.');route.tg_chat_id=Number(peer);}else{route.rc_room_id=peer;}
 return {backend:b.id,change:{revision:editing.route?editing.revision:b.revision,previous_id:editing.route?.id||'',route}};
}
function setBusy(value) {busy=value;for(const id of ['name','mm-channel','peer-channel','author','check','save','cancel'])$(id).disabled=value;$('backend').disabled=value||!!editing?.route;$('save').textContent=value?'Применение…':'Сохранить связку';render();}
async function perform(save) {
 let body;try{body=payload();if(!body)return;}catch(e){message('form-message',e.message,true);return;}
 setBusy(true);message('form-message',save?'Проверяем доступ и применяем настройки…':'Проверяем доступ к двум каналам…');
 try{
  const result=await api(save?'/api/routes':'/api/check',body);
  if(save){$('editor').hidden=true;editing=null;await refresh(true);message('notice','Связка сохранена. Мост переподключается с новыми настройками.');$('add').focus();}
  else message('form-message',`Доступ подтверждён: ${result.mattermost} ↔ ${result.peer}.`);
 }catch(e){message('form-message',e.message,true);}
 finally{setBusy(false);}
}
$('add').addEventListener('click',()=>openEditor());$('cancel').addEventListener('click',()=>{$('editor').hidden=true;editing=null;$('add').focus();});
$('backend').addEventListener('change',()=>{setPlatform();message('form-message','');});$('refresh').addEventListener('click',()=>refresh());$('search').addEventListener('input',render);$('filter').addEventListener('change',render);
$('route-form').addEventListener('submit',e=>{e.preventDefault();perform(true);});$('check').addEventListener('click',()=>perform(false));
for(const id of ['name','author'])$(id).addEventListener('input',()=>message('form-message',''));
for(const id of ['mm-channel','peer-channel'])$(id).addEventListener('input',()=>{message('form-message','');const r=editing?.route;$('remap-note').hidden=!r||(r.mm_channel_id===$('mm-channel').value.trim()&&String(r.tg_chat_id||r.rc_room_id)===$('peer-channel').value.trim());});
refresh();setInterval(()=>{if(!busy&&!editing)refresh(true);},15000);
