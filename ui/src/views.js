import {text, bytes, MetricCard, EmptyState, DeploymentTable, OperationList, Button, StatusBadge} from './components.js';

import {element,routeLink,Panel,Facts,JsonDetails,CommandCard,commandLine,InventoryTable,LinkList,Tabs,PaginationBar} from './primitives.js';
import {DomainView} from './domains.js';
import {Navigation,destination,appDestinations,swarmDestinations,appPath} from './navigation.js';
import {HistoryView} from './history.js';
import {renderDeploymentDetails,renderAppOverviewKpis} from './deployment-details.js';
import {MetricSeries,MetricSummary,METRIC_CATEGORIES,updateSeriesCard} from './metrics.js';
import {flattenAttributes,formatBytes,formatCpu,formatIdentity,formatImage,hashBadge,looksLikeHash,shortHash} from './format.js';
import {describeCronTarget,renderCronKpis,renderCronRunsTable,renderMemoryGrantsTable} from './workloads.js';

const time=value=>value && new Date(value).getUTCFullYear()>2000 ? new Date(value).toLocaleString() : 'Not received';
const labelOf=record=>formatIdentity(record.identity);

const logBodyText=record=>typeof record.body==='string'?record.body:record.body?.stringValue??JSON.stringify(record.body??{});
function logLevelOf(record){
  const raw=String(record.level||record.attributes?.['otel.severity_text']?.stringValue||'').trim().toLowerCase();
  if(raw){
    if(raw.startsWith('warn'))return 'warn';
    if(raw.startsWith('err'))return 'error';
    if(raw.startsWith('fat')||raw.startsWith('crit'))return 'fatal';
    if(raw.startsWith('deb')||raw.startsWith('tra'))return 'debug';
    if(raw.startsWith('inf'))return 'info';
  }
  const msg=logBodyText(record);
  if(/\b(fatal|panic)\b/i.test(msg))return 'fatal';
  if(/\b(error|err=|exception|failed)\b/i.test(msg))return 'error';
  if(/\b(warn|warning)\b/i.test(msg))return 'warn';
  if(/\bdebug\b/i.test(msg))return 'debug';
  return 'info';
}
function formatLogStamp(value){
  if(!value)return '—';
  const d=new Date(value);
  if(!Number.isFinite(d.getTime())||d.getUTCFullYear()<=2000)return '—';
  const pad=(n,len=2)=>String(n).padStart(len,'0');
  const now=new Date();
  const sameDay=d.getFullYear()===now.getFullYear()&&d.getMonth()===now.getMonth()&&d.getDate()===now.getDate();
  const hms=`${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(),3)}`;
  return sameDay?hms:`${pad(d.getMonth()+1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export {MetricSeries};

function LogRecords(records,{wrap=false}={}) {
  const list=element('div','log-records'+(wrap?' is-wrapped':''));
  for(const record of records){
    const level=logLevelOf(record);
    const message=logBodyText(record);
    const row=element('div','log-record');
    row.dataset.level=level;
    row.observationKey=String(record.id??JSON.stringify([record.observedAt,record.identity,record.body]));
    const entry=element('details','log-entry');
    const summary=element('summary','log-line');
    const stamp=element('time','log-time',formatLogStamp(record.observedAt));
    stamp.title=time(record.observedAt);
    const levelBadge=element('span','log-level',level.toUpperCase());
    levelBadge.dataset.level=level;
    const source=element('span','log-source',labelOf(record));
    if(record.identity?.instance)source.title=`Instance: ${record.identity.instance}`;
    const bodySpan=element('span','log-body',message);
    summary.append(stamp,levelBadge,source,bodySpan);
    const detail=element('div','log-detail');
    const metaRow=element('div','history-detail-meta');
    metaRow.append(element('span','muted',time(record.observedAt)),element('span','muted',labelOf(record)));
    if(record.identity?.instance){
      const podChip=element('span','hash-chip','pod '+shortHash(record.identity.instance));
      podChip.title=record.identity.instance;
      metaRow.append(podChip);
    }
    if(record.identity?.revision){
      const revChip=element('span','hash-chip','rev '+shortHash(record.identity.revision));
      revChip.title=record.identity.revision;
      metaRow.append(revChip);
    }
    detail.append(metaRow,element('pre','code-block',message));
    const flat=flattenAttributes(record.attributes);
    const chips=element('div','series-attrs');
    for(const [k,v] of Object.entries(flat)){
      if(['log.file.path','otel.severity_text','otel.severity_number'].includes(k))continue;
      chips.append(element('span','attr-chip',`${k}: ${v}`));
    }
    if(chips.children.length)detail.append(chips);
    entry.append(summary,detail);
    row.append(entry);
    list.append(row);
  }
  return list;
}

// Reuse metric/log row identities so live refreshes preserve expanded labels and browser scroll anchors.
function reconcileObservations(container,next){
  const previous=container.firstElementChild;
  const sameKind=previous&&(previous.className===next.className||(previous.classList.contains('log-records')&&next.classList.contains('log-records')));
  if(!sameKind){container.replaceChildren(next);return;}
  if(next.classList.contains('log-records')){
    previous.className=next.className;
    const rows=new Map([...previous.children].map(row=>[row.observationKey,row]));const wanted=new Set();let cursor=previous.firstElementChild;
    for(const incoming of [...next.children]){
      const key=incoming.observationKey;wanted.add(key);const current=rows.get(key)||incoming;
      if(current!==cursor)previous.insertBefore(current,cursor);cursor=current.nextElementSibling;
    }
    for(const row of [...previous.children])if(!wanted.has(row.observationKey))row.remove();
    return;
  }
  if(next.className==='metric-categories'){
    const existingCards=new Map([...previous.querySelectorAll('.series-card')].map(card=>[card.observationKey,card]));
    const wasAdvancedOpen=previous.querySelector('.metric-advanced-disclosure')?.open||false;
    for(const incoming of [...next.querySelectorAll('.series-card')]){
      const existing=existingCards.get(incoming.observationKey);
      if(existing){
        updateSeriesCard(existing,incoming);
        incoming.replaceWith(existing);
      }
    }
    const nextAdvanced=next.querySelector('.metric-advanced-disclosure');
    if(nextAdvanced&&wasAdvancedOpen)nextAdvanced.open=true;
    container.replaceChildren(next);
    return;
  }
  container.replaceChildren(next);
}

export class Pages {
  constructor(root,{api,propose}) {
    this.navigation=Navigation(document.querySelector('.navigation'));this.root=root;this.api=api;this.propose=propose;this.state={};this.sequence=0;this.requesting=false;this.snapshot=null;this.approvalTimers=new Set();this.swarmNames=new Map();
    document.addEventListener('click',event=>{
      const link=event.target.closest('a[data-route]');if(!link||event.button!==0||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey)return;
      event.preventDefault();const target=new URL(link.href,location);if(target.href===location.href){this.navigation.select(this.page,this.appName,this.appView);return;}history.pushState(null,'',link.href);this.navigate();
    });
    addEventListener('popstate',()=>this.navigate());
    // Accept links from the previous anchor-based dashboard without losing local authorization.
    if(['/overview','/deployments','/operations','/observability'].includes(location.hash.replace('#','/')))history.replaceState(null,'',location.hash.replace('#','/'));
    this.navigate();
    // Live updates are pushed over SSE (/api/events); this interval is only an offline fallback.
    setInterval(()=>{if(!document.hidden&&!this.paused&&!this.state?.live)this.refresh();},15000);
    document.addEventListener('visibilitychange',()=>{if(!document.hidden&&!this.paused)this.refresh();});
  }
  recordSwarms(list){
    for(const item of list||[]){if(item?.id&&item?.name)this.swarmNames.set(item.id,item.name);}
  }
  swarmLabel(id){
    if(!id||id==='default')return 'default';
    if(this.swarmNames.has(id))return this.swarmNames.get(id);
    return id.startsWith('sw_')&&id.length>14?shortHash(id,10):id;
  }
  navigateTo(path){
    history.pushState(null,'',path);
    this.navigate();
  }
  command(args,host) {return commandLine(args,this.connection||{},host);}
  setConnection(state) {this.connection=state;for(const code of this.root.querySelectorAll(".cli-command"))text(code,this.command(JSON.parse(code.dataset.cliArgs),code.dataset.cliHost));}
  domainContext() {const sequence=this.sequence;return {api:this.api,snapshot:()=>this.snapshot,connection:()=>this.connection||{},recordSwarms:list=>this.recordSwarms(list),swarmLabel:id=>this.swarmLabel(id),navigateTo:path=>this.navigateTo(path),selectSwarmTab:tab=>{if(this.swarmName){this.swarmTab=tab;this.navigation.select(this.page,this.appName,this.appView,this.swarmName,tab);}},openConnection:()=>{const panel=document.getElementById('link-panel');if(panel){panel.hidden=false;panel.scrollIntoView?.({behavior:'smooth',block:'start'});document.getElementById('controller-url')?.focus();}},command:(args,host)=>this.command(args,host),current:()=>this.sequence===sequence};}
  proposalContext() {const sequence=this.sequence;return {api:this.api,connection:()=>this.connection||{},current:()=>this.sequence===sequence,timers:this.approvalTimers,onComplete:()=>{this.refresh();}};}
  reset() {this.sequence++;this.requesting=false;this.data=null;this.snapshot=null;this.swarmNames.clear();this.navigate();}
  heading(title,description,parent) {
    const displayTitle=looksLikeHash(title)?shortHash(title,12):title;
    document.title=`Hostlier · ${displayTitle}`;
    const titleEl=document.getElementById('page-title');
    text(titleEl,displayTitle);
    titleEl.title=displayTitle!==title?title:'';
    text(document.getElementById('page-description'),description);
    const crumbs=document.getElementById('breadcrumbs');crumbs.replaceChildren();crumbs.hidden=!parent;
    if(parent)crumbs.append(routeLink(`← ${parent.label}`,parent.path));
  }
  navigate() {
    for(const timer of this.approvalTimers)clearTimeout(timer);
    this.approvalTimers.clear();
    this.sequence++;this.requesting=false;this.paused=false;this.domain=null;this.data=null;this.detailSignature=null;this.diagnosticError=null;this.component=null;this.actionButtons=null;this.observedFacts=null;this.appOverviewKpis=null;this.memoryGrantsBody=null;this.cronKpis=null;this.cronRunsBody=null;this.readFailures={};this.diagnosticLoaded=false;this.workflowBody=null;this.appName=null;this.appView=null;this.swarmName=null;this.swarmTab=null;this.appOperations=null;this.appGridSignature=null;this.tunnels=[];this.historyView=null;this.runtimePanel=null;this.runtimeBusy=false;this.runtimeVersion=0;this.runtimeMetadata=false;this.lastMetricRecords=[];this.metricCategory='all';this.metricScope='all';this.showAdvancedMetrics=false;this.lastStreamGen=this.snapshot?.generation??null;this.lastStreamTelemetry=this.telemetryKey(this.snapshot);this.lastStreamId=this.snapshot?.id??null;this.root.replaceChildren();this.error=element('p','notice');this.error.hidden=true;this.root.append(this.error);
    const parts=location.pathname.split('/').filter(Boolean);this.page=parts[0]||'overview';
    try{this.identity=parts[1]?decodeURIComponent(parts[1]):null;}catch{this.identity=null;this.page='missing';}
    const query=new URLSearchParams(location.search);
    if(this.page==='deployments'&&this.identity){
      this.appName=this.identity;this.appView=query.get('view')||'overview';
      if(!appDestinations.some(item=>item.key===this.appView))this.appView='overview';
    }
    if(this.page==='swarms'&&this.identity){
      this.swarmName=this.identity;this.swarmTab=query.get('tab')||'apps';
      if(!swarmDestinations.some(item=>item.key===this.swarmTab))this.swarmTab='apps';
    }
    if(this.identity&&query.get('app')&&['operations','resources','recovery'].includes(this.page)){this.appName=query.get('app');this.appView=this.page==='operations'?'activity':'resources';}
    this.navigation.select(this.page,this.appName,this.appView,this.swarmName,this.swarmTab);
    const info=destination(this.page);const title=info?.label||'Page not found';
    const appInfo=appDestinations.find(item=>item.key===this.appView);
    const swarmInfo=swarmDestinations.find(item=>item.key===this.swarmTab);
    text(document.getElementById('page-section'),this.appName?'Application / '+appInfo.label:this.swarmName?'Swarm / '+swarmInfo.label:info?.group||'Hostlier');
    this.heading(this.identity||this.appName||title,appInfo?.description||swarmInfo?.description||info?.description||'Use the navigation to return to your dashboard.',this.appName?(this.page==='deployments'?{label:'All applications',path:'/overview'}:{label:this.appName+' / '+appInfo.label,path:appPath(this.appName,this.appView)}):this.identity?{label:this.page==='tunnels'?'Apps & tunnels':title,path:this.page==='tunnels'?'/overview':'/'+this.page}:null);
    if(this.page==='deployments'&&['logs','activity'].includes(this.appView))this.history(this.appView==='logs'?'logs':'activity',this.appName);
    else if(this.appName&&this.appView==='metrics')this.observability();
    else if(this.page==='overview'||this.page==='deployments'&&!this.identity)this.overview();
    else if(this.page==='operations'&&!this.identity)this.history('activity',new URLSearchParams(location.search).get('app'));
    else if(this.page==='logs')this.history('logs');
    else if(this.page==='observability')this.observability();
    else if(this.identity&&['deployments','operations','tunnels'].includes(this.page))this.detail();
    else if(['swarms','secrets','resources','hosts','recovery','access','settings','workflows','functions'].includes(this.page)){const body=element('div');this.root.append(body);this.domain=new DomainView(body,this.page,this.identity,this.domainContext());}
    else this.root.append(EmptyState('Page not found','Use the navigation to open your dashboard.'));
    this.update(this.snapshot,this.state);this.refresh();document.querySelector('main').focus({preventScroll:true});window.scrollTo(0,0);
  }
  overview() {
    this.overviewSwarm=new URLSearchParams(location.search).get('swarm')||'all';
    this.overviewPage=1;
    this.overviewPageSize=12;
    this.overviewSummary=element('div','overview-summary');
    const bar=element('div','overview-actions');
    this.appSummary=element('p','application-summary','Loading applications…');
    const quickLinks=element('div','inline-form-actions');
    quickLinks.append(
      routeLink('Swarms →','/swarms','button'),
      routeLink('Workflows & run →','/workflows','button'),
      routeLink('Serverless functions →','/functions','button')
    );
    bar.append(this.appSummary,quickLinks);
    this.swarmFilterBar=element('div','metric-toolbar');
    this.appGrid=element('div','application-grid');this.appPager=element('div');this.tunnelNotice=element('p','inventory-freshness');this.tunnelNotice.hidden=true;this.tunnelNotice.setAttribute('role','status');
    this.root.append(this.overviewSummary,bar,this.swarmFilterBar,this.tunnelNotice,this.appGrid,this.appPager);
  }
  renderOverviewSummary(apps,observations) {
    const isMemory=this.snapshot?.runtime==='memory'||(apps.length>0&&apps.every(a=>a.spec?.kind==='memory'));
    const strip=element('div','kpi-strip');
    const makeCard=(label,value,detail,{meta='',link=null,linkLabel='',tone='default'}={})=>{
      const card=element('article','kpi-card');
      const head=element('div','kpi-card-head');head.append(element('span','kpi-label',label));
      if(meta)head.append(element('span','kpi-meta',meta));
      card.append(head,element('strong','kpi-value',value));
      if(detail)card.append(element('p','kpi-detail',detail));
      if(link)card.append(routeLink(linkLabel,link,'kpi-link text-link'));
      if(tone!=='default')card.dataset.tone=tone;
      return card;
    };
    if(isMemory){
      const exportCount=apps.reduce((sum,a)=>sum+Object.keys(a.spec?.exports||{}).length,0);
      strip.append(
        makeCard('Memory exports',`${apps.length} export${apps.length===1?'':'s'}`,`${exportCount} exposed path${exportCount===1?'':'s'}`,{meta:'memory'}),
        makeCard('Protocols','WebDAV · S3','Scoped time-bounded grants'),
        makeCard('Retention','Host files kept','Removing an export never deletes files'),
        makeCard('Controller',this.snapshot?.hostname||'Memory mode','Storage controller',{link:'/settings',linkLabel:'Controller settings →'})
      );
      this.overviewSummary.replaceChildren(strip);
      return;
    }
    const cronCount=apps.filter(a=>a.spec?.kind==='cron').length;
    const workflowCount=apps.filter(a=>a.spec?.kind==='workflow').length;
    const functionCount=apps.filter(a=>a.spec?.kind==='function').length;
    const serviceApps=apps.filter(a=>!['cron','memory','workflow'].includes(a.spec?.kind));
    const running=serviceApps.filter(a=>{const obs=observations.get(a.name);return obs?.available&&obs.running;}).length;
    const oomCount=serviceApps.filter(a=>observations.get(a.name)?.oomKilled).length;
    let totalCpu=0,hasCpu=false,totalMem=0,hasMem=false;
    for(const obs of observations.values()){
      if(obs.usage?.cpuCores!=null){totalCpu+=obs.usage.cpuCores;hasCpu=true;}
      if(obs.usage?.memoryBytes!=null){totalMem+=obs.usage.memoryBytes;hasMem=true;}
    }
    const telemetry=this.snapshot?.telemetry;
    const detailBits=[];
    if(functionCount)detailBits.push(`${functionCount} function${functionCount===1?'':'s'}`);
    if(workflowCount)detailBits.push(`${workflowCount} workflow${workflowCount===1?'':'s'}`);
    if(cronCount)detailBits.push(`${cronCount} cron${cronCount===1?'':'s'}`);
    detailBits.push(`${this.tunnels.length} tunnel${this.tunnels.length===1?'':'s'}`);
    strip.append(
      makeCard('Workloads',serviceApps.length?`${running} / ${serviceApps.length} running`:cronCount?`${cronCount} cron job${cronCount===1?'':'s'}`:'0 apps',oomCount?`${oomCount} out of memory`:detailBits.join(' · '),{meta:oomCount?'Attention':this.snapshot?.runtime||'',tone:oomCount?'attention':'default'}),
      makeCard('Workload CPU',hasCpu?formatCpu(totalCpu):'—',hasCpu?'Combined across active apps':'Waiting for usage samples'),
      makeCard('Workload Memory',hasMem?formatBytes(totalMem):'—',hasMem?'Active working set across apps':'Waiting for usage samples'),
      makeCard('Server & Workflows',telemetry?.fresh?'Live stream':telemetry?'Idle':this.snapshot?.runtime||'Connecting',this.snapshot?.hostname?`Host · ${this.snapshot.hostname}`:'Controller monitoring',{link:'/observability',linkLabel:'Server metrics →'})
    );
    this.overviewSummary.replaceChildren(strip);
  }
  renderApplications(apps) {
    const swarmIds=[...new Set(apps.map(a=>a.swarmId||'default'))].sort((a,b)=>(a==='default'?-1:b==='default'?1:a.localeCompare(b)));
    const activeSwarm=this.overviewSwarm||'all';
    if(this.swarmFilterBar){
      this.swarmFilterBar.replaceChildren();
      if(swarmIds.length>1||activeSwarm!=='all'){
        const group=element('div','pill-group');group.setAttribute('role','group');group.setAttribute('aria-label','Filter by swarm');
        for(const [id,label] of [['all','All swarms'],...swarmIds.map(s=>[s,this.swarmLabel(s)])]){
          const btn=element('button','pill-button'+(activeSwarm===id?' active':''),label);btn.type='button';
          btn.addEventListener('click',()=>{this.overviewSwarm=id;this.overviewPage=1;this.appGridSignature=null;this.renderApplications(this.data?.applications||apps);});
          group.append(btn);
        }
        this.swarmFilterBar.append(group);
      }
    }
    const visibleApps=activeSwarm==='all'?apps:apps.filter(a=>(a.swarmId||'default')===activeSwarm||this.swarmLabel(a.swarmId||'default')===activeSwarm);
    const entries=[...visibleApps.map(app=>({...app,kind:'app'})),...(activeSwarm==='all'?(this.tunnels||[]):[]).map(tunnel=>({...tunnel,kind:'tunnel'}))];
    const pageSize=this.overviewPageSize||12;
    const totalPages=Math.max(1,Math.ceil(entries.length/pageSize));
    if((this.overviewPage||1)>totalPages)this.overviewPage=totalPages;
    const currentPage=this.overviewPage||1;
    const pageEntries=entries.slice((currentPage-1)*pageSize,currentPage*pageSize);
    const observations=new Map((this.snapshot?.applications||[]).map(app=>[app.name,app]));
    const signature=JSON.stringify([activeSwarm,currentPage,pageSize,entries, [...observations.values()].map(({name,available,running,status,readyReplicas,desiredReplicas,restartCount,oomKilled,usage})=>({name,available,running,status,readyReplicas,desiredReplicas,restartCount,oomKilled,cpu:usage?.cpuCores,mem:usage?.memoryBytes})),this.snapshot?.hostname,this.snapshot?.runtime,this.snapshot?.telemetry?.fresh,this.state.stale]);if(signature===this.appGridSignature)return;this.appGridSignature=signature;
    this.renderOverviewSummary(visibleApps,observations);
    const existing=new Map([...this.appGrid.querySelectorAll('.application-card')].map(card=>[card.dataset.key,card]));
    for(const node of [...this.appGrid.children])if(!node.classList.contains('application-card'))node.remove();
    text(this.appSummary,`${visibleApps.length} app${visibleApps.length===1?'':'s'} · ${this.tunnels.length} tunnel${this.tunnels.length===1?'':'s'}${activeSwarm!=='all'?' · swarm: '+this.swarmLabel(activeSwarm):''}${this.state.stale?' · Showing last received status':''}`);
    if(this.appPager)this.appPager.replaceChildren();
    if(!entries.length){this.appGrid.replaceChildren();this.appGrid.append(EmptyState('No apps or tunnels yet','Deploy an app or connect a tunnel from the CLI to get started.'));return;}
    let cursor=this.appGrid.firstElementChild;const retained=new Set();
    for(const app of pageEntries){
      const tunnel=app.kind==='tunnel', key=app.kind+':'+app.name;
      const isMemory=!tunnel&&app.spec?.kind==='memory';
      const isCron=!tunnel&&app.spec?.kind==='cron';
      const isWorkflow=!tunnel&&app.spec?.kind==='workflow';
      const isFunction=!tunnel&&app.spec?.kind==='function';
      const observed=observations.get(app.name);const card=existing.get(key)||routeLink('',tunnel?'/tunnels/'+encodeURIComponent(app.name):appPath(app.name),'application-card');card.dataset.name=app.name;card.dataset.key=key;retained.add(key);card.replaceChildren();
      const top=element('div','application-card-top');const badge=StatusBadge();
      const statusLabel=tunnel?app.status:isCron?(app.status||'scheduled'):(isMemory||isWorkflow)?(app.status||'running'):observed?.available?(observed.oomKilled?'out of memory':observed.status==='sleeping'?'sleeping':observed.running?'running':'stopped'):isFunction?(app.status||'sleeping'):'unavailable';
      const statusTone=tunnel?(app.status==='connected'?'active':'default'):isCron?(app.status==='paused'?'default':'active'):(isMemory||isWorkflow)?(app.status==='stopped'?'default':'active'):observed?.oomKilled?'attention':observed?.available&&observed.running?'active':'default';
      badge.update(statusLabel,statusTone);
      top.append(element('span','application-symbol',app.name.slice(0,1).toUpperCase()),badge.node);
      const name=element('div','application-name-row');
      const typeLabel=tunnel?'Tunnel':isMemory?'Memory':isCron?'Cron':isWorkflow?'Workflow':isFunction?'Function':'App';
      name.append(element('h2','app-name',app.name),element('span','workload-type',typeLabel));
      if(!tunnel&&app.swarmId&&app.swarmId!=='default')name.append(element('span','workload-type',this.swarmLabel(app.swarmId)));
      const addressText=tunnel?(app.url||'Tunnel'):isMemory?`${Object.keys(app.spec?.exports||{}).length} exported path${Object.keys(app.spec?.exports||{}).length===1?'':'s'}`:isCron?describeCronTarget(app.spec).summary:isWorkflow?(app.spec?.api?.route||app.spec?.schedule||'Durable workflow'):app.url||app.spec?.route||'Private application';
      card.append(top,name,element('p','application-address',addressText));
      if(!tunnel){
        const stats=element('div','application-stats');
        const addStat=(k,v)=>{const item=element('div','application-stat');item.append(element('span','',k),element('strong','',v));stats.append(item);};
        if(isMemory){
          const exps=Object.values(app.spec?.exports||{});
          const protos=[...new Set(exps.flatMap(e=>e.protocols||[]))].map(p=>p.toUpperCase()).join(' · ')||'WebDAV';
          const ro=exps.every(e=>e.readOnly);
          addStat('Exports',String(exps.length));
          addStat('Protocols',protos);
          addStat('Access',ro?'Read-only':'Read-write');
        }else if(isCron){
          const target=describeCronTarget(app.spec);
          addStat('Schedule',app.spec?.schedule||'—');
          addStat('Time zone',app.spec?.timeZone||'UTC');
          addStat('Driver',target.driver);
        }else if(isWorkflow){
          addStat('Package',app.spec?.source?.workflow?.package||'—');
          addStat('API',app.spec?.api?.route?(app.spec.api.auth?.mode||'controller'):'Off');
          addStat('Schedule',app.spec?.schedule||'On-demand');
        }else if(isFunction){
          addStat('Auth',(app.spec?.auth?.mode||'public').toUpperCase());
          addStat('Idle sleep',app.spec?.idleTimeout||'5m');
          addStat('Timeout',`${app.spec?.timeoutSeconds||30}s`);
        }else{
          const replicas=observed?.available?`${observed.readyReplicas??'—'}/${observed.desiredReplicas}`:'—';
          const cpuStr=observed?.usage?.cpuCores!=null?formatCpu(observed.usage.cpuCores):app.spec?.resources?.cpu?`${app.spec.resources.cpu} CPU lim`:'—';
          const memStr=observed?.usage?.memoryBytes!=null?formatBytes(observed.usage.memoryBytes):app.spec?.resources?.memory?`${app.spec.resources.memory} lim`:'—';
          const sidecarCount=Object.keys(app.spec?.sidecars||{}).length;
          const attachedCrons=Object.keys(app.spec?.cron||{}).length;
          addStat('Replicas',replicas);
          addStat('CPU',cpuStr);
          addStat('Memory',memStr);
          if(attachedCrons>0)addStat('Crons',`${attachedCrons} job${attachedCrons===1?'':'s'}`);
          else if(sidecarCount>0)addStat('Containers',String(1+sidecarCount));
          else if(observed?.restartCount>0)addStat('Restarts',String(observed.restartCount));
        }
        card.append(stats);
      }
      const bottom=element('div','application-card-bottom');
      const imgInfo=tunnel?{label:'Bridge · '+app.bridgeId,full:''}:isMemory?{label:'Memory controller',full:''}:isCron?{label:describeCronTarget(app.spec).driver+' schedule',full:''}:isWorkflow?{label:'Durable workflow',full:''}:formatImage(app.spec?.image,{compact:true});
      const leftLabel=element('span','',imgInfo.label||'Application');
      if(imgInfo.full)leftLabel.title=imgInfo.full;
      bottom.append(leftLabel,element('span','',tunnel?'View tunnel →':isMemory?'View exports →':isCron?'View schedule →':isWorkflow?'Manage workflow →':isFunction?'Invoke & inspect →':'Open dashboard →'));card.append(bottom);if(card!==cursor)this.appGrid.insertBefore(card,cursor);cursor=card.nextElementSibling;
    }
    for(const [name,card] of existing)if(!retained.has(name))card.remove();
    if(this.appPager&&entries.length>pageSize){
      const pager=PaginationBar({
        total:entries.length,
        page:currentPage,
        pageSize,
        pageSizes:[12,24,48],
        onPage:next=>{this.overviewPage=next;this.appGridSignature=null;this.renderApplications(this.data?.applications||apps);},
        onPageSize:size=>{this.overviewPageSize=size;this.overviewPage=1;this.appGridSignature=null;this.renderApplications(this.data?.applications||apps);},
      });
      pager.classList.add('pagination-bar--grid');
      this.appPager.replaceChildren(pager);
    }
  }
  history(kind,app=null) {
    const sequence=this.sequence;const body=element('div');this.root.append(body);
    this.historyView=new HistoryView(body,{api:this.api,current:()=>sequence===this.sequence,kind,app});
    if(kind==='logs'&&app){
      this.runtimePanel=element('details','json-details');this.runtimePanel.append(element('summary','','Current runtime output'));
      this.runtimePanel.append(element('p','muted','Read directly from the running workload. Availability depends on the pod or container still being present.'));
      this.component=element('select','filter-input');this.component.setAttribute('aria-label','Log component');const main=element('option','','main');main.value='';this.component.append(main);
      this.diagnosticError=element('p','notice');this.diagnosticError.hidden=true;this.diagnosticBody=element('pre','code-block log-tail','Open to read runtime output.');
      this.component.addEventListener('change',()=>{this.runtimeVersion++;this.runtimeBusy=false;this.diagnosticError.hidden=true;text(this.diagnosticBody,'Loading runtime output…');this.refreshRuntime();});
      this.runtimePanel.append(this.component,this.diagnosticError,this.diagnosticBody);this.root.append(this.runtimePanel);
      this.runtimePanel.addEventListener('toggle',()=>{if(this.runtimePanel.open)this.refreshRuntime();});
    }
  }
  async refreshRuntime(){
    if(this.runtimeBusy||!this.appName)return;this.runtimeBusy=true;const sequence=this.sequence,version=this.runtimeVersion;
    const endpoint='/api/deployments/'+encodeURIComponent(this.appName);
    try{
      if(!this.runtimeMetadata){const data=await this.api(endpoint);if(sequence!==this.sequence||version!==this.runtimeVersion)return;this.runtimeMetadata=true;for(const name of Object.keys(data.spec?.sidecars||{})){const option=element('option','',name);option.value=name;this.component.append(option);}}
      const tail=await this.api(endpoint+'/logs'+(this.component.value?'?component='+encodeURIComponent(this.component.value):''));
      if(sequence!==this.sequence||version!==this.runtimeVersion)return;this.diagnosticError.hidden=true;text(this.diagnosticBody,tail.text||'No log output.');
    }catch(error){if(sequence===this.sequence&&version===this.runtimeVersion){text(this.diagnosticError,error.message);this.diagnosticError.hidden=false;}}
    finally{if(sequence===this.sequence&&version===this.runtimeVersion)this.runtimeBusy=false;}
  }
  operations() {const list=element('div','operation-list');this.root.append(list);this.operationsList=OperationList(list);}
  detail() {
    this.detailBody=element('div');this.root.append(this.detailBody);this.detailBody.append(EmptyState('Loading details','Reading the controller’s latest retained state.'));
  }
  telemetryKey(snapshot) {
    const t=snapshot?.telemetry;
    return t?`${t.accepted??0}:${t.rejected??0}:${t.lastReceivedAt||''}`:null;
  }
  update(snapshot,state) {
    const prevGen=this.lastStreamGen;
    const prevTel=this.lastStreamTelemetry;
    const prevId=this.lastStreamId;
    this.snapshot=snapshot;this.state=state;
    const apps=snapshot?.applications||[];
    if(this.page==='overview'||this.page==='deployments'&&!this.identity)this.renderApplications(this.data?.applications||apps);
    if(this.page==='operations'&&!this.identity&&!this.historyView)this.operationsList((this.data?.operations||snapshot?.operations||[]).filter(op=>!new URLSearchParams(location.search).get('app')||op.name===new URLSearchParams(location.search).get('app')));
    if(this.page==='deployments'&&this.identity&&this.data){
      const observed=apps.find(a=>a.name===this.identity);
      if(this.appOverviewKpis)this.appOverviewKpis.replaceChildren(renderAppOverviewKpis(this.data,observed));
      if(this.observedFacts){const open=this.observedFacts.querySelector('details')?.open;this.observedFacts.replaceChildren(this.healthFacts(observed));if(open)this.observedFacts.querySelector('details').open=true;}
      this.actionButtons?.forEach(button=>button.disabled=!state.live||state.busy||this.data.status==='deleted');
    }
    if(this.page==='observability'||this.appView==='metrics'){
      this.updateTelemetryHealth();
      if(this.metricSummary&&this.lastMetricRecords?.length)this.renderMetricSummary();
    }
    // Reactively refresh views when the SSE stream reports controller state or telemetry changes.
    if(snapshot&&!this.paused&&!document.hidden){
      const gen=snapshot.generation??null;
      const tel=this.telemetryKey(snapshot);
      const id=snapshot.id??null;
      this.lastStreamGen=gen;
      this.lastStreamTelemetry=tel;
      this.lastStreamId=id;
      const genChanged=prevGen!==null&&gen!==null&&gen!==prevGen;
      const telChanged=prevTel!==null&&tel!==null&&tel!==prevTel;
      const idChanged=prevId!==null&&id!==null&&id!==prevId;
      if(genChanged){
        if(this.domain)this.domain.nextRead=0;
        this.refresh();
      }else if(telChanged&&(this.page==='observability'||this.appView==='metrics'||this.page==='logs'||this.appView==='logs'||this.page==='hosts')){
        if(this.domain)this.domain.nextRead=0;
        this.refresh();
      }else if(idChanged&&(this.runtimePanel?.open||(this.page==='operations'&&this.identity&&['queued','running'].includes(this.data?.status)))){
        this.refresh();
      }
    }
  }
  healthFacts(observed) {
    const available=observed?.available;
    const root=element('div');root.append(Facts([['Status',available?(observed.running?'Running':'Stopped'):'Unavailable'],['Ready replicas',available?`${observed.readyReplicas??'—'} / ${observed.desiredReplicas}`:'—'],['CPU',observed?.usage?.cpuCores!=null?`${observed.usage.cpuCores.toFixed(3)} cores`:'Unavailable'],['Memory',observed?.usage?.memoryBytes!=null?bytes(observed.usage.memoryBytes):'Unavailable']]));
    const details=element('details','json-details');details.append(element('summary','','Observation details'),Facts([['Restarts',available?observed.restartCount:'—'],['Out of memory',observed?.oomKilled==null?'Unknown':String(observed.oomKilled)],['Observed',time(observed?.observedAt)],['Measurements',observed?.usage?.reason||(!observed?.usage?'Waiting for measurements':observed.usage.available?'Available':'Unavailable')],['Reason',observed?.reason||'—']]));root.append(details);return root;
  }
  async refresh() {
    if(this.requesting||!this.api||this.page==='missing')return;
    const sequence=this.sequence;this.requesting=true;let diagnostic=false;
    try {
      if(this.historyView){await this.historyView.refresh();if(this.runtimePanel?.open)await this.refreshRuntime();return;}
      if(this.page==='overview'||this.page==='deployments'&&!this.identity){await this.refreshOverview(sequence);return;}
      if(this.domain){await this.domain.refresh();return;}
      if(this.page==='observability'||this.appView==='metrics'){await this.refreshTelemetry(sequence);return;}
      const endpoint=`/api/${this.page==='overview'?'deployments':this.page}${this.identity?'/'+encodeURIComponent(this.identity):''}`;
      const result=await this.api(endpoint);
      if(sequence!==this.sequence)return;
      if(this.page==='operations'&&this.appName&&result.name!==this.appName)throw new Error('This operation does not belong to the selected app.');
      this.data=result;this.readFailures.metadata=null;this.error.hidden=true;
      if(this.identity){
        // Rebuild metadata only when it changes, preserving expanded sections and keyboard focus on steady captures.
        const signature=JSON.stringify(result);if(this.detailSignature!==signature){this.detailSignature=signature;this.renderDetail(result);this.update(this.snapshot,this.state);}
        if(this.page==='deployments'&&this.memoryGrantsBody){
          try{const grants=await this.api('/api/memory/'+encodeURIComponent(this.identity)+'/grants');if(sequence!==this.sequence)return;renderMemoryGrantsTable(this.memoryGrantsBody,grants);}
          catch(error){if(sequence===this.sequence)this.memoryGrantsBody.replaceChildren(element('p','muted',error.message));}
        }
        if(this.page==='deployments'&&this.cronRunsBody){
          const [st,runs]=await Promise.allSettled([this.api(endpoint+'/cron'),this.api(endpoint+'/cron/runs')]);
          if(sequence!==this.sequence)return;
          const cronStatus=st.status==='fulfilled'?st.value:null;
          const runList=runs.status==='fulfilled'?(runs.value.runs||[]):[];
          if(this.cronKpis)this.cronKpis.replaceChildren(renderCronKpis(result,cronStatus,runs.status==='fulfilled'?runList:null));
          if(runs.status==='fulfilled')renderCronRunsTable(this.cronRunsBody,{appName:this.identity,runs:runList,api:this.api});
          else this.cronRunsBody.replaceChildren(element('p','muted',runs.reason?.message||'Run history unavailable.'));
        }
        if(this.page==='deployments'&&this.workflowBody){
          try{const workflows=await this.api(endpoint+'/workflows');if(sequence!==this.sequence)return;this.workflowBody.replaceChildren(InventoryTable([['Step',row=>row.step],['Status',row=>row.status]],Array.isArray(workflows)?workflows:workflows.steps||[],{emptyTitle:'No retained workflow steps',emptyDescription:'Package provisioning steps appear here when this deployment uses them.'}));}
          catch(error){if(sequence===this.sequence)this.workflowBody.replaceChildren(element('p','muted',error.message));}
        }
        if(this.page==='deployments'&&this.appView==='activity'){
          try{const activity=await this.api('/api/operations');if(sequence!==this.sequence)return;
          this.appOperations((activity.operations||[]).filter(operation=>operation.name===this.appName));
          for(const link of this.detailBody.querySelectorAll('a[href^="/operations/"]'))link.href=link.pathname+'?app='+encodeURIComponent(this.appName);
          this.activityError.hidden=true;}catch(error){if(sequence!==this.sequence)return;text(this.activityError,error.message);this.activityError.hidden=false;}
        }
        if(this.page==='tunnels'){this.update(this.snapshot,this.state);return;}
        if(this.page==='deployments'&&this.appView!=='logs'){this.update(this.snapshot,this.state);return;}
        diagnostic=true;
        const tail=await this.api(endpoint+(this.page==='deployments'?'/logs'+(this.component?.value?'?component='+encodeURIComponent(this.component.value):''):'/events'));
        if(sequence!==this.sequence)return;
        this.diagnosticLoaded=true;this.readFailures.diagnostic=null;this.diagnosticError.hidden=true;text(this.diagnosticBody,this.page==='deployments'?tail.text||'No log output.':(tail.entries||[]).map(e=>`${e.timestamp||''} ${e.level||''} ${e.message||''}`.trim()).join('\n')||'No retained execution events.');
      }
      this.update(this.snapshot,this.state);
    }catch(error){if(sequence===this.sequence){
      const node=diagnostic&&this.diagnosticError?this.diagnosticError:this.error;
      const cached=diagnostic?this.diagnosticLoaded:!!this.data;const kind=diagnostic?'diagnostic':'metadata';
      this.readFailures[kind]??=Date.now();node.className=cached?'read-warning':'notice';
      text(node,cached?'Refresh delayed · Keeping last received data':error.message);node.title=error.message;
      node.hidden=cached&&Date.now()-this.readFailures[kind]<10000;
    }}
    finally{if(sequence===this.sequence)this.requesting=false;}
  }
  async refreshOverview(sequence) {
    // The two inventories can fail independently; retain successful data from either.
    const [apps,tunnels]=await Promise.allSettled([this.api('/api/deployments'),this.api('/api/tunnels')]);
    if(sequence!==this.sequence)return;
    if(apps.status==='fulfilled'){this.data=apps.value;this.error.hidden=true;}
    else {text(this.error,this.data?'App inventory refresh delayed · Showing last received data':apps.reason.message);this.error.hidden=false;}
    if(tunnels.status==='fulfilled'){
      if(!Array.isArray(tunnels.value))throw new Error('Unexpected tunnel inventory response.');
      this.tunnels=tunnels.value;this.tunnelNotice.hidden=true;
    }else{
      const unconfigured=tunnels.reason.code==='INVALID_CONFIG'&&tunnels.reason.message==='Tunnel gateway is not configured';
      text(this.tunnelNotice,unconfigured?'Tunnels are not configured on this controller.':this.tunnels.length?'Tunnel status refresh delayed · Showing last received data':'Tunnel inventory unavailable');
      this.tunnelNotice.hidden=false;
    }
    this.update(this.snapshot,this.state);
  }
  renderTunnel(data) {
    this.heading(data.name,'Tunnel connection status.',{label:'Apps & tunnels',path:'/overview'});
    const panel=Panel('Tunnel');const badge=StatusBadge();badge.update(data.status);panel.content.append(badge.node);
    panel.content.append(Facts([['Public URL',data.url],['Bridge',data.bridgeId],['Connection limit',data.connections],['Expires',time(data.expiresAt)]]));
    const details=element('details','json-details');details.append(element('summary','','Connection details'),Facts([['Connector URL',data.connectUrl]]));panel.content.append(details);this.detailBody.append(panel.node);
  }
  renderDetail(data) {
    const component=this.component?.value||'';
    const expanded=new Set([...this.detailBody.querySelectorAll('details[open]')].map(node=>node.querySelector('summary')?.textContent));
    this.detailBody.replaceChildren();this.detailSignature=JSON.stringify(data);
    if(this.page==='tunnels'){this.renderTunnel(data);return;}
    if(this.page==='deployments')this.renderDeployment(data);else this.renderOperation(data);
    if(this.page==='deployments'&&this.appView!=='logs'){for(const details of this.detailBody.querySelectorAll('details'))if(expanded.has(details.querySelector('summary')?.textContent))details.open=true;return;}
    const diagnostics=Panel(this.page==='deployments'?'Application logs':'Execution events','Updates automatically from the live controller stream.');
    this.diagnosticLoaded=false;this.diagnosticError=element('p','notice');this.diagnosticError.hidden=true;this.diagnosticBody=element('pre','code-block log-tail','Loading…');
    if(this.page==='deployments'){
      this.component=element('select','filter-input');this.component.setAttribute('aria-label','Log component');
      for(const name of ['main',...Object.keys(data.spec?.sidecars||{})]){const option=element('option','',name);option.value=name==='main'?'':name;option.selected=option.value===component;this.component.append(option);}
      this.component.addEventListener('change',()=>{this.sequence++;this.requesting=false;this.refresh();});diagnostics.content.append(this.component);
    }
    diagnostics.content.append(this.diagnosticError,this.diagnosticBody);this.detailBody.append(diagnostics.node);
    for(const details of this.detailBody.querySelectorAll('details'))if(expanded.has(details.querySelector('summary')?.textContent))details.open=true;
  }
  renderDeployment(data) {renderDeploymentDetails(this,data);}
  renderOperation(data) {
    const summary=Panel('Operation','The controller owns execution, including when this dashboard is closed.');
    const badge=StatusBadge();badge.update(data.status,['failed','interrupted'].includes(data.status)?'attention':'default');summary.content.append(badge.node);
    summary.content.append(Facts([['Operation ID',hashBadge(data.id)],['Kind',data.kind],['Action',data.action||'—'],['Status',data.status],[data.kind?.startsWith('resource')?'Resource':'Application',data.name],['Requested by',data.actor],['Plan ID',hashBadge(data.planId)],['Superseded by',data.supersededBy?hashBadge(data.supersededBy):'—']]));
    if(data.name){const resource=data.kind?.startsWith('resource');summary.content.append(routeLink(resource?'Open resource →':'Open deployment →',(resource?'/resources/':'/deployments/')+encodeURIComponent(data.name)));}
    if(data.supersededBy)summary.content.append(routeLink('Open replacement operation →','/operations/'+encodeURIComponent(data.supersededBy)));
    this.detailBody.append(summary.node);
    if(data.error){const error=Panel('Failure details','Reported by the controller.');error.content.append(element('pre','code-block',`${data.error.code||'Failure'}: ${data.error.message||'No further detail reported'}`));this.detailBody.append(error.node);}
    const request=Panel('Request details','Retained inputs and reviewed workflow metadata.');request.content.append(InventoryTable([['Step',row=>row.id||row.key],['Summary',row=>(row.summary||[]).join(' · ')],['Reused',row=>row.reuse?'Yes':'No']],data.workflow||[],{emptyTitle:'No package workflow steps'}),JsonDetails('Advanced operation receipt',data));
    request.content.append(CommandCard('Follow this operation',['operation',data.id,'--watch'],args=>this.command(args)));this.detailBody.append(request.node);
  }
  observability() {
    const initial=new URLSearchParams(location.search);
    this.telemetryLoaded=[false,false];this.telemetrySignatures=[];this.telemetryScope=null;this.paused=false;this.before=0;this.beforeTime=null;
    this.appliedFilters=new URLSearchParams();
    for(const key of ['app','component','revision'])if(initial.get(key))this.appliedFilters.set(key,initial.get(key));
    if(this.appName)this.appliedFilters.set('app',this.appName);
    this.logFilters={q:initial.get('q')||'',level:initial.get('level')||'',window:initial.get('window')||''};
    this.logWrap=false;this.lastLogRecords=[];
    this.obsTab=initial.get('tab')||(this.logFilters.q||this.logFilters.level||this.logFilters.window?'logs':'metrics');
    this.metricCategory='all';this.metricScope='all';this.showAdvancedMetrics=false;this.lastMetricRecords=[];

    const syncObsURL=()=>{
      const address=new URLSearchParams(this.appliedFilters);
      if(this.appName){address.delete('app');address.set('view','metrics');}
      else{
        if(this.obsTab&&this.obsTab!=='metrics')address.set('tab',this.obsTab);
        if(this.logFilters.q)address.set('q',this.logFilters.q);
        if(this.logFilters.level)address.set('level',this.logFilters.level);
        if(this.logFilters.window)address.set('window',this.logFilters.window);
      }
      history.replaceState(null,'',(this.appName?appPath(this.appName):'/observability')+(address.size?'?'+address:''));
    };

    const filters=element('form','observation-filters');this.filters={};
    for(const [key,label,placeholder]of [['app','Application','All applications'],['component','Component','All components'],['revision','Revision','All revisions']]){
      if(this.appName&&key==='app')continue;
      const field=element('label','field-label',label);const input=element('input','filter-input');input.value=this.appliedFilters.get(key)||'';input.placeholder=placeholder;input.maxLength=200;input.name=key;this.filters[key]=input;field.append(input);filters.append(field);
    }
    filters.append(Button({label:'Apply filters',onClick:()=>{}}));filters.lastChild.type='submit';
    filters.addEventListener('submit',event=>{
      event.preventDefault();
      const q=new URLSearchParams();
      if(this.appName)q.set('app',this.appName);
      for(const[key,input]of Object.entries(this.filters))if(input.value.trim())q.set(key,input.value.trim());
      this.appliedFilters=q;this.metricScope='all';this.sequence++;this.requesting=false;this.before=0;this.beforeTime=null;
      syncObsURL();this.refresh();
    });
    this.pause=Button({label:'Pause updates',onClick:()=>{this.paused=!this.paused;text(this.pause,this.paused?'Resume live updates':'Pause updates');if(!this.paused){this.before=0;this.beforeTime=null;this.sequence++;this.requesting=false;this.refresh();}}});
    filters.append(this.pause);
    this.root.append(filters);

    this.historyStatus=element('p','history-status','Loading observations…');this.root.append(this.historyStatus);

    this.metricSummary=element('div','metric-summary-host');
    const metricPanel=Panel('Metrics','Categorized measurements grouped by resource type. Values and units are normalized automatically.');
    this.metricToolbar=element('div','metric-toolbar');
    this.metricBody=element('div');
    metricPanel.content.append(this.metricToolbar,this.metricBody);

    const health=Panel('Agent delivery','Delivery freshness is separate from workload readiness.');this.telemetryFacts=health.content;

    if(this.appName){
      this.logsBody=element('div');
      this.older=Button({label:'Older logs'});this.older.hidden=true;
      this.root.append(this.metricSummary,metricPanel.node);
      return;
    }

    // Searchable normal log viewer panel for the Logs tab.
    const logs=Panel('Logs','Live log stream with full-text search, severity filtering, and expandable attributes.');
    const logSearchForm=element('form','log-search-form');
    const searchInput=element('input','filter-input log-search-input');
    searchInput.name='q';searchInput.type='search';searchInput.placeholder='Search log messages…';searchInput.maxLength=256;searchInput.value=this.logFilters.q;searchInput.setAttribute('aria-label','Search logs');
    const levelSelect=element('select','filter-input');levelSelect.name='level';levelSelect.setAttribute('aria-label','Log level');
    for(const [val,lbl] of [['','All levels'],['debug','Debug'],['info','Info'],['warn','Warn'],['error','Error'],['fatal','Fatal']]){
      const opt=element('option','',lbl);opt.value=val;opt.selected=val===this.logFilters.level;levelSelect.append(opt);
    }
    const windowSelect=element('select','filter-input');windowSelect.name='window';windowSelect.setAttribute('aria-label','Time range');
    for(const [val,lbl] of [['','Recent'],['1','Past hour'],['2','Past 2 hours'],['6','Past 6 hours'],['24','Past 24 hours'],['168','Past 7 days'],['720','Past 30 days']]){
      const opt=element('option','',lbl);opt.value=val;opt.selected=val===this.logFilters.window;windowSelect.append(opt);
    }
    const searchBtn=Button({label:'Search',variant:'primary'});searchBtn.type='submit';
    const clearBtn=Button({label:'Clear',onClick:()=>{
      searchInput.value='';
      for(const opt of levelSelect.children)opt.selected=false;
      if(levelSelect.children[0])levelSelect.children[0].selected=true;
      for(const opt of windowSelect.children)opt.selected=false;
      if(windowSelect.children[0])windowSelect.children[0].selected=true;
      applyLogSearch();
    }});
    const wrapBtn=Button({label:'Wrap lines',onClick:()=>{
      this.logWrap=!this.logWrap;
      wrapBtn.classList.toggle('active',this.logWrap);
      wrapBtn.setAttribute('aria-pressed',String(this.logWrap));
      this.logsBody.querySelector('.log-records')?.classList.toggle('is-wrapped',this.logWrap);
    }});
    wrapBtn.setAttribute('aria-pressed','false');
    const updateClearVisibility=()=>{clearBtn.hidden=!(this.logFilters.q||this.logFilters.level||this.logFilters.window);};
    const applyLogSearch=()=>{
      this.logFilters={q:searchInput.value.trim(),level:levelSelect.value,window:windowSelect.value};
      updateClearVisibility();
      this.before=0;this.beforeTime=null;this.sequence++;this.requesting=false;
      syncObsURL();this.refresh();
    };
    updateClearVisibility();
    logSearchForm.addEventListener('submit',event=>{event.preventDefault();applyLogSearch();});
    searchInput.addEventListener('search',()=>{if(!searchInput.value.trim()&&this.logFilters.q)applyLogSearch();});
    levelSelect.addEventListener('change',applyLogSearch);
    windowSelect.addEventListener('change',applyLogSearch);
    logSearchForm.append(searchInput,levelSelect,windowSelect,searchBtn,clearBtn,wrapBtn);

    this.logStreamMeta=element('p','log-stream-meta','Loading log stream…');
    this.logsBody=element('div','log-stream-host');
    this.latestLogs=Button({label:'← Latest logs',onClick:()=>{this.before=0;this.beforeTime=null;this.paused=false;text(this.pause,'Pause updates');this.sequence++;this.requesting=false;this.refresh();}});
    this.latestLogs.hidden=true;
    this.older=Button({label:'Older logs',onClick:()=>{if(this.nextBefore){this.before=this.nextBefore;this.beforeTime=this.nextBeforeTime||null;this.paused=true;text(this.pause,'Resume live updates');this.refresh();}}});
    this.older.hidden=true;
    const logsFooter=element('div','log-stream-footer');
    logsFooter.append(this.latestLogs,this.older);
    logs.content.append(logSearchForm,this.logStreamMeta,this.logsBody,logsFooter);

    this.obsTabs=Tabs([
      {id:'metrics',label:'Metrics',panel:[this.metricSummary,metricPanel.node]},
      {id:'logs',label:'Logs',panel:logs.node},
      {id:'delivery',label:'Collector & delivery',panel:health.node},
    ],{active:this.obsTab,onChange:tab=>{this.obsTab=tab;syncObsURL();},ariaLabel:'Observability sections'});
    this.root.append(this.obsTabs.node);
  }
  renderMetricToolbar(records) {
    this.metricToolbar.replaceChildren();
    if(!records.length)return;

    // On controller-wide monitoring, let the user isolate Server (Node) metrics vs individual apps.
    if(!this.appName){
      const hasNode=records.some(r=>!r.identity?.application&&r.identity?.node);
      const apps=[...new Set(records.map(r=>r.identity?.application).filter(Boolean))].sort();
      if((hasNode&&apps.length)||apps.length>1){
        const scopeGroup=element('div','pill-group');
        scopeGroup.setAttribute('role','group');scopeGroup.setAttribute('aria-label','Metric scope');
        const scopes=[['all','All'],...(hasNode?[['node','Server']]:[]),...apps.map(a=>[a,a])];
        if(!scopes.some(([id])=>id===this.metricScope))this.metricScope='all';
        for(const [id,label] of scopes){
          const btn=element('button','pill-button'+(this.metricScope===id?' active':''),label);btn.type='button';
          btn.addEventListener('click',()=>{this.metricScope=id;this.renderMetricView();});
          scopeGroup.append(btn);
        }
        this.metricToolbar.append(scopeGroup);
      }
    }

    const catGroup=element('div','pill-group');
    catGroup.setAttribute('role','group');catGroup.setAttribute('aria-label','Metric category');
    const categories=[['all','All'],...METRIC_CATEGORIES.slice(0,4).map(c=>[c.id,c.label.split(' ')[0]])];
    for(const [id,label] of categories){
      const btn=element('button','pill-button'+(this.metricCategory===id?' active':''),label);btn.type='button';
      btn.addEventListener('click',()=>{this.metricCategory=id;this.renderMetricView();});
      catGroup.append(btn);
    }
    const advBtn=element('button','pill-button'+(this.showAdvancedMetrics?' active':''),this.showAdvancedMetrics?'Hide low-level':'Show low-level');
    advBtn.type='button';
    advBtn.addEventListener('click',()=>{this.showAdvancedMetrics=!this.showAdvancedMetrics;this.renderMetricView();});
    catGroup.append(advBtn);
    this.metricToolbar.append(catGroup);
  }
  renderMetricSummary() {
    if(!this.metricSummary)return;
    const records=this.lastMetricRecords||[];
    if(!records.length){this.metricSummary.replaceChildren();return;}
    const observed=(this.snapshot?.applications||[]).find(a=>a.name===this.appName);
    this.metricSummary.replaceChildren(MetricSummary(records,{appName:this.appName,observed,snapshot:this.snapshot}));
  }
  renderMetricView() {
    const records=this.lastMetricRecords||[];
    this.renderMetricSummary();
    this.renderMetricToolbar(records);
    if(!records.length){
      reconcileObservations(this.metricBody,EmptyState('No matching metric samples','Check agent delivery and your application, component, and revision filters.','activity'));
      return;
    }
    const rendered=MetricSeries(records,{omitApp:!!this.appName,category:this.metricCategory,scope:this.metricScope,showAdvanced:this.showAdvancedMetrics});
    if(!rendered.children.length){
      reconcileObservations(this.metricBody,EmptyState('No metrics in this category','Try switching to All categories or enabling low-level metrics.','activity'));
      return;
    }
    reconcileObservations(this.metricBody,rendered);
  }
  updateTelemetryHealth() {
    const telemetry=this.snapshot?.telemetry;
    this.telemetryFacts.replaceChildren(Facts([['Collectors configured',telemetry?.collectors??0],['Delivery',this.state.stale?'Stale · last known delivery':telemetry?.fresh?'Receiving':telemetry?'No recent delivery':'No telemetry received'],['Managed collector',telemetry?.managed?.state||'Not managed'],['Collector detail',telemetry?.managed?.reason||'—'],['Last batch',time(telemetry?.lastReceivedAt)],['Accepted samples',telemetry?.accepted??0],['Rejected samples',telemetry?.rejected??0]]));
  }
  async fetchMetricHistory(baseQuery,sequence) {
    const first=await this.api('/api/observability?'+baseQuery+'&signal=metrics');
    const records=[...(first.records||[])];
    let nextBefore=first.nextBefore;
    let nextBeforeTime=first.nextBeforeTime;
    // Fetch up to 2 additional bounded pages when a busy cluster emits >40 metrics per scrape,
    // so trend charts show meaningful multi-sample history instead of 1-2 points.
    for(let page=1;page<3&&nextBefore&&records.length<600;page++){
      if(sequence!==this.sequence)return {records};
      const nextQuery=new URLSearchParams(baseQuery);
      nextQuery.set('before',String(nextBefore));
      if(nextBeforeTime)nextQuery.set('beforeTime',nextBeforeTime);
      try{
        const more=await this.api('/api/observability?'+nextQuery+'&signal=metrics');
        if(sequence!==this.sequence)return {records};
        const incoming=more.records||[];
        if(!incoming.length)break;
        records.push(...incoming);
        nextBefore=more.nextBefore;
        nextBeforeTime=more.nextBeforeTime;
      }catch{break;}
    }
    return {records};
  }
  async refreshTelemetry(sequence) {
    const metricQuery=new URLSearchParams(this.appliedFilters);metricQuery.set('limit','200');
    const logQuery=new URLSearchParams(this.appliedFilters);logQuery.set('limit','100');
    if(this.logFilters?.q)logQuery.set('q',this.logFilters.q);
    if(this.logFilters?.level)logQuery.set('level',this.logFilters.level);
    if(this.logFilters?.window){
      const hours=Number(this.logFilters.window);
      if(hours>0&&hours<=720){
        const to=Date.now();
        logQuery.set('from',new Date(to-hours*3600000).toISOString());
        logQuery.set('to',new Date(to).toISOString());
      }
    }
    if(this.before){
      logQuery.set('before',String(this.before));
      if(this.beforeTime)logQuery.set('beforeTime',this.beforeTime);
    }
    const scope=JSON.stringify([this.appliedFilters.toString(),this.logFilters||{}]);
    if(scope!==this.telemetryScope){this.telemetryScope=scope;this.telemetryLoaded=[false,false];this.telemetrySignatures=[];this.lastMetricRecords=[];this.lastLogRecords=[];this.metricSummary.replaceChildren();this.metricToolbar.replaceChildren();this.metricBody.replaceChildren();this.logsBody.replaceChildren();}
    const requests=[this.fetchMetricHistory(metricQuery,sequence)];if(!this.appName)requests.push(this.api('/api/observability?'+logQuery+'&signal=logs'));const results=await Promise.allSettled(requests);
    if(sequence!==this.sequence)return;
    const containers=[this.metricBody,this.logsBody];const retrying=[];
    results.forEach((result,index)=>{
      if(result.status==='rejected'){retrying.push(index?'logs':'metrics');if(!this.telemetryLoaded[index]){if(index)this.older.hidden=true;containers[index].replaceChildren(EmptyState(index?'Logs unavailable':'Metrics unavailable',result.reason.message,'activity'));}return;}
      const records=result.value.records||[];
      const signature=JSON.stringify(records);
      if(signature!==this.telemetrySignatures[index]){
        this.telemetrySignatures[index]=signature;
        if(index===0){
          this.lastMetricRecords=records;
          this.renderMetricView();
        }else{
          this.lastLogRecords=records;
          reconcileObservations(containers[index],records.length?LogRecords(records,{wrap:this.logWrap}):EmptyState('No matching log records','Try clearing your search or widening your time range and filters.','activity'));
          if(this.obsTabs)this.obsTabs.setCount('logs',records.length);
          if(this.logStreamMeta){
            const bits=[`${records.length} log line${records.length===1?'':'s'}`];
            if(this.logFilters?.q)bits.push(`matching "${this.logFilters.q}"`);
            if(this.logFilters?.level)bits.push(`level: ${this.logFilters.level}`);
            if(this.logFilters?.window)bits.push(`past ${this.logFilters.window}h`);
            text(this.logStreamMeta,bits.join(' · '));
          }
        }
      }
      this.telemetryLoaded[index]=true;
      if(index){this.nextBefore=result.value.nextBefore;this.nextBeforeTime=result.value.nextBeforeTime||null;this.older.hidden=!this.nextBefore;if(this.latestLogs)this.latestLogs.hidden=!this.before;}
    });
    text(this.historyStatus,retrying.length?`Retrying ${retrying.join(' and ')} · Showing last received data`:`${this.paused?'Paused history':'Live stream · Updates on new batches'} · Last synced ${new Date().toLocaleTimeString()}`);
    this.error.hidden=true;
  }
}

export {element,routeLink,Panel,Facts,JsonDetails} from "./primitives.js";
