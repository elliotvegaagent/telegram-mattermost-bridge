'use strict';
const $=id=>document.getElementById(id);
let catalog={rows:[],standards:[]},plan=null,working=false,limit=60,sequence=0;
const label=p=>p==='mattermost'?'Mattermost':'Rocket.Chat';
const statusNames={missing:'Можно импортировать',compare:'Сравнить изображения',active:'Связаны',pending:'Импорт не завершён'};
function text(tag,value,cls){const e=document.createElement(tag);e.textContent=value;if(cls)e.className=cls;return e;}
function notice(value,error=false){$('status').hidden=!value;$('status').textContent=value;$('status').classList.toggle('error',error);}
async function api(path,body){const r=await fetch(path,{method:body?'POST':'GET',headers:body?{'Content-Type':'application/json','X-Bridge-Request':'1'}:{},body:body?JSON.stringify(body):undefined,signal:AbortSignal.timeout(70000)});const result=await r.json();if(!r.ok)throw new Error(result.error||'Запрос не выполнен. Обновите каталог.');return result;}
function imageURL(source,name){return '/api/emojis/image?'+new URLSearchParams({backend:$('bridge').value,source,name});}
function lock(value){working=value;for(const id of ['bridge','source','reload','import','close'])$(id).disabled=value;$('import').disabled=value||(plan?.permission==='denied'&&!['reuse','linked'].includes(plan.status));render();}
function render(){
 const search=$('query').value.toLowerCase(),state=$('state').value;
 const rows=catalog.rows.filter(r=>r.source===$('source').value&&(state==='all'||r.status===state)&&(r.name+' '+r.target_name+' '+(r.aliases||[]).join(' ')).includes(search));
 $('rows').replaceChildren();
 for(const row of rows.slice(0,limit)){
  const tr=document.createElement('tr'),source=document.createElement('td');
  source.append(text('span',':'+row.name+':','route-name'));if(row.aliases?.length)source.append(text('small','Также: '+row.aliases.join(', ')));
  const target=text('td',row.status==='missing'?'Будет выбрано при предпросмотре':':'+row.target_name+':');target.dataset.title='Код на другой стороне';
  const state=text('td',statusNames[row.status]||row.status);state.dataset.title='Состояние';
  const action=document.createElement('td'),button=text('button','Предпросмотр','row-edit');button.disabled=working;button.addEventListener('click',()=>preview(row));action.append(button);tr.append(source,target,state,action);$('rows').append(tr);
 }
 if(!rows.length){const tr=document.createElement('tr'),td=text('td','Пользовательские эмодзи не найдены.','empty');td.colSpan=4;tr.append(td);$('rows').append(tr);}
 $('count').textContent=`Показано ${Math.min(rows.length,limit)} из ${rows.length}.`;$('more').hidden=rows.length<=limit;
 const groups=catalog.standards.filter(g=>g.mattermost.concat(g.rocketchat).join(' ').includes(search));
 $('standard-title').textContent=`Стандартные соответствия: ${catalog.standards.length} символов`;$('standard-rows').replaceChildren();
 for(const group of groups.slice(0,100))$('standard-rows').append(text('p',`${group.unicode}  MM: ${group.mattermost.join(', ')} ↔ RC: ${group.rocketchat.join(', ')}`));
 if(groups.length>100)$('standard-rows').append(text('p','Первые 100 соответствий. Уточните поиск по коду.'));
}
async function load(){if(!$('bridge').value)return;const current=++sequence;lock(true);notice('Загружаем каталоги двух рабочих пространств…');$('preview').hidden=true;plan=null;try{const result=await api('/api/emojis?'+new URLSearchParams({backend:$('bridge').value}));if(current!==sequence)return;catalog=result;if(!catalog.rows.some(r=>r.source===$('source').value)&&catalog.rows.length)$('source').value=catalog.rows[0].source;limit=60;$('permissions').textContent=catalog.permissions?.rocketchat==='denied'?'Для импорта в Rocket.Chat у технической учётки пока нет разрешения manage-emoji. Импорт в Mattermost проверяется отдельно.':'Для загрузки нужны права на создание пользовательских эмодзи на принимающей стороне.';notice('');}catch(e){catalog={rows:[],standards:[]};notice(e.message,true);}finally{lock(false);}}
async function preview(row){lock(true);notice('Сравниваем изображения…');plan=null;$('preview').hidden=true;try{
 const p=await api('/api/emojis/plan',{backend:$('bridge').value,source:row.source,name:row.name});plan=p;
 $('source-image').src=imageURL(p.source,p.name);$('source-caption').textContent=`${label(p.source)} · :${p.name}:`;
 const target=row.status==='compare'?p.name:(p.status==='linked'||p.status==='reuse'?p.target_name:null);
 $('target-figure').hidden=!target;if(target){$('target-image').src=imageURL(p.source==='mattermost'?'rocketchat':'mattermost',target);$('target-caption').textContent=`${label(p.source==='mattermost'?'rocketchat':'mattermost')} · :${target}:`;}
 const descriptions={conflict:'Изображения отличаются. Создадим отдельную копию; существующий эмодзи сохранится.',import:'Создадим пользовательский эмодзи и сохраним соответствие для реакций в обе стороны.',reuse:'Изображения совпадают. Используем существующий эмодзи без загрузки копии.',linked:'Изображения проверены, соответствие уже сохранено.'};
 $('plan-description').textContent=descriptions[p.status]+` Целевой код: :${p.target_name}:`;
 $('plan-message').textContent=p.permission==='denied'&&!['reuse','linked'].includes(p.status)?'У технической учётки Rocket.Chat нет разрешения manage-emoji. Загрузка недоступна до выдачи этого права.':'';$('preview').hidden=false;$('import').hidden=p.status==='linked';$('import').textContent=p.status==='reuse'?'Связать существующие':'Импортировать и связать';notice('');$('preview').scrollIntoView({block:'nearest'});
 }catch(e){notice(e.message,true);}finally{lock(false);}}
$('import').addEventListener('click',async()=>{if(!plan||working)return;lock(true);$('plan-message').textContent='Импортируем и проверяем результат…';try{await api('/api/emojis/import',{backend:$('bridge').value,source:plan.source,name:plan.name,fingerprint:plan.fingerprint});await load();notice('Эмодзи связан. Соответствие сохранено для обоих направлений.');}catch(e){$('plan-message').textContent=e.message+' Повторный запуск не создаст лишнюю копию.';}finally{lock(false);}});
$('close').addEventListener('click',()=>{$('preview').hidden=true;plan=null;});$('reload').addEventListener('click',load);$('bridge').addEventListener('change',load);$('source').addEventListener('change',()=>{$('preview').hidden=true;plan=null;limit=60;render();});for(const id of ['query','state'])$(id).addEventListener('input',()=>{limit=60;render();});$('more').addEventListener('click',()=>{limit+=60;render();});
(async()=>{try{const backends=await api('/api/state');for(const b of backends.filter(b=>b.platforms?.includes('rocketchat'))){const o=text('option',b.name);o.value=b.id;$('bridge').append(o);}if(!$('bridge').value){notice('Нет доступного Rocket.Chat-моста с каталогом эмодзи.',true);render();return;}await load();}catch(e){notice(e.message,true);}})();
