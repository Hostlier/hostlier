import {Button,EmptyState,Icon,StatusBadge,text} from './components.js';
import {element,routeLink,Panel,Facts,CommandCard,LinkList,InventoryTable,Tabs,humanTime,values,shellArgument} from './primitives.js';
import {formatBytes,formatCpu,formatDuration,formatPercent,hashBadge,imageNode,UsageBar} from './format.js';
import {extractNodeSummary} from './metrics.js';
import {renderWorkflowsInventory,renderWorkflowDetail,renderFunctionsInventory} from './workloads.js';
import {submitProposal as runProposal} from './proposals.js';
import {buildAppAccessPanel} from './app-access.js';
import {buildWorkflowRegisterPanel,buildWorkflowRunPanel,buildWorkflowRunActionsPanel,buildFunctionRegisterPanel} from './workload-forms.js';
import {renderSwarmsIndex,renderSwarmDetail,renderSecretsPage,renderSecretsTable} from './swarms.js';

const state=value=>{const badge=StatusBadge();badge.update(value||'Unknown',['failed','interrupted','revoked','expired','unavailable'].includes(value)?'attention':['running','ready','succeeded','active','verified'].includes(value)?'active':'default');return badge.node;};
const resourceLink=name=>name?routeLink(name,'/resources/'+encodeURIComponent(name)):'—';
const duration=seconds=>seconds>=86400?`${seconds/86400} days`:seconds>=3600?`${seconds/3600} hours`:`${seconds||0} seconds`;

// Domain views read independent sections so an unavailable feature never looks like an empty inventory.
export class DomainView {
 constructor(root,page,identity,context){this.root=root;this.page=page;this.identity=identity;this.context=context;this.nextRead=0;this.results={};this.signature=null;this.approvalTimers=new Set();this.workflowFilter={kind:'all',status:'all'};const q=new URLSearchParams(location.search);this.activeTab=q.get('tab')||'';this.secretSwarmFilter=q.get('swarm')||'all';this.swarmFilter=q.get('swarm')||'all';root.append(EmptyState('Loading '+(page==='recovery'?'recovery':page),'Reading the controller’s inventory.'));}
 setTab(tab){
  this.activeTab=tab;
  const q=new URLSearchParams(location.search);
  if(tab)q.set('tab',tab);else q.delete('tab');
  history.replaceState(null,'',location.pathname+(q.size?'?'+q:''));
  if(this.page==='swarms'&&this.identity)this.context.selectSwarmTab?.(tab);
 }
 get definitions(){
  if(this.page==='overview')return {resources:'/api/resources',hosts:'/api/hosts',jobs:'/api/recovery/jobs'};
  if(this.page==='swarms'){
   if(this.identity){
    const enc=encodeURIComponent(this.identity);
    return {swarm:'/api/swarms/'+enc,swarmApps:'/api/swarms/'+enc+'/apps',swarms:'/api/swarms',apps:'/api/deployments',runs:'/api/workflows',functions:'/api/functions',resources:'/api/resources',secrets:'/api/settings/secrets'};
   }
   return {swarms:'/api/swarms',apps:'/api/deployments',functions:'/api/functions',resources:'/api/resources',secrets:'/api/settings/secrets'};
  }
  if(this.page==='secrets')return {secrets:'/api/settings/secrets',swarms:'/api/swarms'};
  if(this.page==='workflows')return this.identity?{run:'/api/workflows/'+encodeURIComponent(this.identity),history:'/api/workflows/'+encodeURIComponent(this.identity)+'/history'}:{runs:'/api/workflows',packages:'/api/packages',secrets:'/api/settings/secrets'};
  if(this.page==='functions')return {functions:'/api/functions',secrets:'/api/settings/secrets'};
  if(this.page==='resources')return this.identity?{resource:'/api/resources/'+encodeURIComponent(this.identity),logs:'/api/resources/'+encodeURIComponent(this.identity)+'/logs'}:{resources:'/api/resources'};
  if(this.page==='hosts')return this.identity?{hosts:'/api/hosts',host:'/api/hosts/'+encodeURIComponent(this.identity)}:{hosts:'/api/hosts',metrics:'/api/observability?signal=metrics&limit=200',capabilities:'/api/controller/capabilities'};
  if(this.page==='recovery')return this.identity?{job:'/api/recovery/'+encodeURIComponent(this.identity)}:{policies:'/api/recovery/policies',backups:'/api/recovery/backups',jobs:'/api/recovery/jobs',destinations:'/api/recovery/destinations'};
  if(this.page==='access')return {clients:'/api/access/clients',grants:'/api/access/authorizations',approval:'/api/access/approval',presets:'/api/access/presets',appAccess:'/api/app-access'};
  return {domains:'/api/settings/domains',secrets:'/api/settings/secrets',doctor:'/api/settings/doctor',fused:'/api/fused'};
 }
 async refresh(){
  if(Date.now()<this.nextRead)return;this.nextRead=Date.now()+15000;
  const definitions=Object.entries(this.definitions);const results=await Promise.allSettled(definitions.map(([,path])=>this.context.api(path)));
  if(!this.context.current())return;
  const retrying=[];
  definitions.forEach(([key],index)=>{const result=results[index];if(result.status==='rejected'){retrying.push(key);if(this.results[key]?.status==='fulfilled')return;}this.results[key]=result;});
  const signature=JSON.stringify(Object.entries(this.results).map(([key,result])=>[key,result.status,result.status==='fulfilled'?result.value:result.reason?.message]));
  if(signature!==this.signature){
   // Never tear down the DOM or cancel active passkey approval polling mid-flow; defer until settled.
   if(this.approvalTimers.size>0){this.deferredRender=true;}
   else{this.signature=signature;this.deferredRender=false;this.render();}
  }
  const freshness=this.root.querySelector('.inventory-freshness');
  if(freshness)text(freshness,retrying.length?'Some updates delayed · Keeping last received data':`Synced ${new Date().toLocaleTimeString()} · Live controller stream`);
 }
 section(key,title,description,render,target=this.root){
  const panel=Panel(title,description);const result=this.results[key];
  if(result?.status==='fulfilled')render(panel.content,result.value);
  else panel.content.append(EmptyState('Unavailable',result?.reason?.message||'This section could not be read from the controller.'));
  target.append(panel.node);return panel;
 }
 command(title,args,description,host){return CommandCard(title,args,args=>this.context.command(args,host),description,host);}
 proposalContext(){
  return {
   api:this.context.api,
   connection:this.context.connection,
   current:this.context.current,
   timers:this.approvalTimers,
   onComplete:()=>{this.nextRead=0;this.refresh();},
   onSettled:()=>{if(this.deferredRender&&this.approvalTimers.size===0){this.deferredRender=false;this.nextRead=0;this.refresh();}},
  };
 }
 // Propose a controller-validated mutation through /v1/approvals using the shared proposal helper.
 submitProposal(options){
  return runProposal(this.proposalContext(),options);
 }
 render(){
  for(const timer of this.approvalTimers)clearTimeout(timer);
  this.approvalTimers.clear();
  this.root.replaceChildren();const page=this.page;
  if(page==='overview')this.overview();
  else if(page==='swarms')this.swarms();
  else if(page==='secrets')this.secrets();
  else if(page==='workflows')this.workflows();
  else if(page==='functions')this.functions();
  else if(page==='resources')this.identity?this.resource():this.resources();
  else if(page==='hosts')this.hosts();
  else if(page==='recovery')this.identity?this.job():this.recovery();
  else if(page==='access')this.access();else this.settings();
  this.root.append(element('p','inventory-freshness',`Synced ${new Date().toLocaleTimeString()} · Live controller stream`));
 }
 swarms(){
  const swarms=this.results.swarms?.status==='fulfilled'?(this.results.swarms.value?.swarms||[]):[];
  if(swarms.length)this.context.recordSwarms?.(swarms);
  const apps=this.results.apps?.status==='fulfilled'?(this.results.apps.value?.applications||[]):[];
  const fns=this.results.functions?.status==='fulfilled'?(this.results.functions.value?.functions||this.results.functions.value||[]):[];
  const resources=this.results.resources?.status==='fulfilled'?(this.results.resources.value?.resources||[]):[];
  const secrets=this.results.secrets?.status==='fulfilled'?(this.results.secrets.value?.secrets||[]):[];
  const submit=opts=>this.submitProposal(opts);
  const command=args=>this.context.command(args);
  if(this.identity){
   if(this.results.swarm?.status==='rejected'&&this.results.swarmApps?.status==='rejected'){
    this.root.append(EmptyState('Swarm unavailable',this.results.swarm?.reason?.message||'Could not read swarm details.'));
    return;
   }
   const swarm=this.results.swarm?.status==='fulfilled'?this.results.swarm.value:(this.results.swarmApps?.value?.swarm||{id:this.identity,name:this.identity});
   const swarmApps=this.results.swarmApps?.status==='fulfilled'?(this.results.swarmApps.value?.applications||[]):apps.filter(a=>(a.swarmId||'default')===(swarm.id||swarm.name));
   const runs=this.results.runs?.status==='fulfilled'?(Array.isArray(this.results.runs.value)?this.results.runs.value:[]):[];
   renderSwarmDetail(this.root,{swarm,swarms,apps:swarmApps,allApps:apps,runs,functions:fns,resources,secrets,activeTab:this.activeTab,onTabChange:tab=>this.setTab(tab),onDeleted:()=>this.context.navigateTo?.('/swarms'),submitProposal:submit,command});
   return;
  }
  if(this.results.swarms?.status==='rejected'){
   this.root.append(element('p','notice',this.results.swarms.reason?.message||'Swarms inventory unavailable on this controller.'));
  }
  renderSwarmsIndex(this.root,{swarms,apps,functions:fns,resources,secrets,submitProposal:submit,command});
 }
 secrets(){
  if(this.results.secrets?.status==='rejected'){
   this.root.append(EmptyState('Unavailable',this.results.secrets.reason?.message||'Secret references could not be read from the controller.'));
   return;
  }
  const secrets=this.results.secrets?.value?.secrets||[];
  const swarms=this.results.swarms?.status==='fulfilled'?(this.results.swarms.value?.swarms||[]):[];
  if(swarms.length)this.context.recordSwarms?.(swarms);
  renderSecretsPage(this.root,{
   secrets,swarms,filter:this.secretSwarmFilter,
   onFilter:next=>{
    this.secretSwarmFilter=next;
    const q=new URLSearchParams(location.search);
    if(next&&next!=='all')q.set('swarm',next);else q.delete('swarm');
    history.replaceState(null,'',location.pathname+(q.size?'?'+q:''));
    this.render();
   },
   command:args=>this.context.command(args),
  });
 }
 workflows(){
  const pCtx=this.proposalContext();
  if(this.identity){
   if(this.results.run?.status==='fulfilled'){
    const run=this.results.run.value;
    renderWorkflowDetail(this.root,{
     run,
     history:this.results.history?.status==='fulfilled'?this.results.history.value:[],
     command:args=>this.context.command(args),
     actionsPanel:run.kind==='application'&&!['succeeded','failed','blocked','cancelled','canceled'].includes(run.status)?buildWorkflowRunActionsPanel(pCtx,run):null,
     api:this.context.api,
     activeTab:this.activeTab,
     onTabChange:tab=>this.setTab(tab),
    });
   }else{
    this.root.append(EmptyState('Workflow run unavailable',this.results.run?.reason?.message||'Could not read workflow run details.'));
   }
   return;
  }
  const runs=this.results.runs?.status==='fulfilled'?this.results.runs.value:[];
  const packages=this.results.packages?.status==='fulfilled'?this.results.packages.value:[];
  const secrets=this.results.secrets?.status==='fulfilled'?(this.results.secrets.value?.secrets||[]):[];
  if(this.results.runs?.status==='rejected'){
   this.root.append(element('p','notice',this.results.runs.reason?.message||'Workflow runs unavailable on this controller.'));
  }
  renderWorkflowsInventory(this.root,{
   runs,packages,filter:this.workflowFilter,
   onFilter:next=>{this.workflowFilter=next;this.render();},
   runPanel:buildWorkflowRunPanel(pCtx,{packages}),
   registerPanel:buildWorkflowRegisterPanel(pCtx,{packages,secrets}),
   activeTab:this.activeTab,
   onTabChange:tab=>this.setTab(tab),
  });
 }
 functions(){
  const pCtx=this.proposalContext();
  const fns=this.results.functions?.status==='fulfilled'?(this.results.functions.value?.functions||this.results.functions.value||[]):[];
  const secrets=this.results.secrets?.status==='fulfilled'?(this.results.secrets.value?.secrets||[]):[];
  if(this.results.functions?.status==='rejected'){
   this.root.append(element('p','notice',this.results.functions.reason?.message||'Functions inventory unavailable on this controller.'));
  }
  renderFunctionsInventory(this.root,{
   functions:fns,ctx:pCtx,
   registerPanel:buildFunctionRegisterPanel(pCtx,{secrets,command:args=>this.context.command(args)}),
   activeTab:this.activeTab,
   onTabChange:tab=>this.setTab(tab),
  });
 }
 overview(){
  const grid=element('div','summary-grid');
  for(const [key,label,field,path]of [['resources','Resources','resources','/resources'],['hosts','Hosts','hosts','/hosts'],['jobs','Recovery jobs','jobs','/recovery']]){
   const result=this.results[key];const card=routeLink('',path,'summary-card');const rows=result?.status==='fulfilled'?values(result.value[field]):null;
   card.append(element('span','',label),element('strong','',rows?rows.length:'—'),element('small','',rows?'Open inventory →':'Inventory unavailable'));grid.append(card);
  }
  this.root.append(grid);
  const jobs=this.results.jobs?.value?.jobs;const attention=values(jobs).filter(job=>['failed','interrupted','awaiting_cutover'].includes(job.status));
  if(attention.length){const panel=Panel('Recovery needs attention','Inspect the retained job before resuming or cutting over.');panel.content.append(LinkList(attention.map(job=>({label:`${job.source} · ${job.status}`,path:'/recovery/'+encodeURIComponent(job.id)}))));this.root.append(panel.node);}
 }
 resources(){
  this.section('resources','Private resources','Last recorded state and application dependencies. Open a resource for a fresh runtime inspection.',(body,data)=>body.append(InventoryTable([
   ['Resource',row=>resourceLink(row.name)],
   ['Engine',row=>row.type],
   ['Recorded state',row=>state(row.status)],
   ['Allocation',row=>[row.spec?.cpu&&`${row.spec.cpu} CPU`,row.spec?.memory,row.spec?.storage&&`${row.spec.storage} storage`].filter(Boolean).join(' · ')||'Default'],
   ['Used by',row=>LinkList((row.dependents||[]).map(name=>({label:name,path:'/deployments/'+encodeURIComponent(name)})))],
  ],data.resources||[],{emptyTitle:'No private resources',emptyDescription:'Create a database or cache from the CLI and it will appear here.'})));
  this.root.append(this.command('Create a resource',['resource','create','TYPE','RESOURCE','--storage','SIZE'],'Choose the engine, name and storage size in your terminal; review the resource plan before approval.'));
 }
 resource(){
  this.section('resource',this.identity,'Fresh inspection of this resource and its dependencies.',(body,data)=>{
   body.append(Facts([['Engine',data.type],['Runtime state',data.runtimeStatus==='unavailable'?'Inspection unavailable':data.status],['CPU allocation',data.spec?.cpu||'Default'],['Memory allocation',data.spec?.memory||'Default'],['Storage',data.spec?.storage],['Image',imageNode(data.spec?.image)],['Runtime ID',hashBadge(data.runtimeId)]]));
   body.append(element('h3','subheading','Connected applications'),LinkList((data.dependents||[]).map(name=>({label:name,path:'/deployments/'+encodeURIComponent(name)}))));
   body.append(routeLink('View backups and recovery →','/recovery?resource='+encodeURIComponent(data.name)+(new URLSearchParams(location.search).get('app')?'&app='+encodeURIComponent(new URLSearchParams(location.search).get('app')):'')));
  });
  this.section('logs','Resource logs','A bounded, redacted tail from the runtime.',(body,data)=>body.append(element('pre','code-block log-tail',data.text||'No log output.')));
  this.root.append(this.command('Inspect resource',['resource','status',this.identity]),this.command('Change allocation',['resource','scale',this.identity,'--cpu','CPU_CORES','--memory','MEMORY_SIZE']),this.command('Create a backup',['resource','backup',this.identity,'--output','BACKUP_FILE']),this.command('Restart resource',['resource','restart',this.identity]));
 }
 buildHostEnrollForm(){
  const form=element('form','inline-form host-enroll-form');
  const fields=element('div','host-enroll-grid');
  const makeField=(label,name,placeholder,required=false)=>{
   const wrap=element('label','field-label',label);
   const input=element('input','filter-input');input.name=name;input.placeholder=placeholder;input.required=required;input.autocomplete='off';
   wrap.append(input);fields.append(wrap);return input;
  };
  const nameInput=makeField('Host name','name','worker-1',true);
  const urlInput=makeField('Server HTTPS URL (optional for reverse tunnel)','url','https://worker-1.example.com:8443',false);
  const fpInput=makeField('Pinned SHA-256 fingerprint','fingerprint','sha256:...',true);
  const submit=Button({label:'Enroll server',variant:'primary'});submit.type='submit';
  const feedback=element('div','proposal-feedback');feedback.hidden=true;
  const actions=element('div','inline-form-actions');
  actions.append(submit);
  if(this.context.openConnection){
   actions.append(Button({label:'Link another controller ↗',onClick:()=>this.context.openConnection()}));
  }
  form.append(fields,actions,feedback);
  form.addEventListener('submit',event=>{
   event.preventDefault();
   const payload={name:nameInput.value.trim(),fingerprint:fpInput.value.trim()};
   if(urlInput.value.trim())payload.url=urlInput.value.trim();
   this.submitProposal({
    endpoint:'/api/hosts/enroll',payload,feedback,submitButton:submit,
    successMessage:`Server "${payload.name}" enrolled.`,
    onSuccess:()=>{nameInput.value='';urlInput.value='';fpInput.value='';},
   });
  });
  return form;
 }
 hosts(){
  if(!this.identity){
   const snapshot=this.context.snapshot?.();
   const metricRecords=this.results.metrics?.status==='fulfilled'?(this.results.metrics.value.records||[]):[];
   const node=extractNodeSummary(metricRecords);
   const apps=snapshot?.applications||[];
   const runningApps=apps.filter(a=>a.available&&a.running).length;

   if(node){
    const strip=element('div','kpi-strip');
    const addKpi=(label,value,detail,{meta='',ratio=null}={})=>{
     const card=element('article','kpi-card');
     const head=element('div','kpi-card-head');head.append(element('span','kpi-label',label));
     if(meta)head.append(element('span','kpi-meta',meta));
     card.append(head,element('strong','kpi-value',value));
     if(ratio!=null&&Number.isFinite(ratio))card.append(UsageBar(ratio,{tone:ratio>=0.85?'attention':'default',label:`${label} ${formatPercent(ratio)}`}));
     if(detail)card.append(element('p','kpi-detail',detail));
     strip.append(card);
    };
    addKpi('Server CPU',node.cpuCores!=null?formatCpu(node.cpuCores):'—',node.uptimeSeconds!=null?`Uptime ${formatDuration(node.uptimeSeconds)}`:node.node,{meta:snapshot?.runtime||''});
    addKpi('Server Memory',node.memUsedBytes!=null?formatBytes(node.memUsedBytes):'—',node.memTotalBytes!=null?`${formatBytes(node.memAvailBytes)} free of ${formatBytes(node.memTotalBytes)}`:'Working set',{meta:node.memRatio!=null?formatPercent(node.memRatio):'',ratio:node.memRatio});
    addKpi('Server Disk',node.diskUsedBytes!=null?formatBytes(node.diskUsedBytes):'—',node.diskCapBytes!=null?`${formatBytes(node.diskAvailBytes)} free of ${formatBytes(node.diskCapBytes)}`:'Filesystem usage',{meta:node.diskRatio!=null?formatPercent(node.diskRatio):'',ratio:node.diskRatio});
    addKpi('Workloads',`${runningApps} / ${apps.length} running`,snapshot?.telemetry?.fresh?'Telemetry collector live':'Telemetry idle');
    this.root.append(strip);
   }

   const local=Panel('Local controller','This server runs workloads locally. Enroll fleet servers below or link another controller.');
   const caps=this.results.capabilities?.status==='fulfilled'?this.results.capabilities.value:null;
   const capLabels=caps?[['sshAccess','SSH access'],['updates','Remote updates'],['migrationPreview','Migration preview'],['migrationPreparation','Migration prep']].filter(([k])=>caps[k]).map(([,l])=>l):[];
   local.content.append(Facts([
    ['Hostname',snapshot?.hostname||node?.node||'Waiting for shared capture'],
    ['Runtime',snapshot?.runtime||'Unknown'],
    ['Workloads',`${runningApps} running of ${apps.length}`],
    ...(node?.uptimeSeconds!=null?[['Server uptime',formatDuration(node.uptimeSeconds)]]:[]),
    ...(capLabels.length?[['Capabilities',capLabels.join(' · ')]]:[]),
    ['Observed',humanTime(snapshot?.observedAt)],
   ]));
   const localActions=element('div','panel-footer-actions');
   localActions.append(routeLink('Open full server metrics & logs →','/observability'));
   if(this.context.openConnection)localActions.append(Button({label:'Connect or switch controller ↗',onClick:()=>this.context.openConnection()}));
   local.content.append(localActions);
   this.root.append(local.node);
  }
  this.section('hosts','Enrolled hosts','Pinned server identities managed by this controller. Open a host to check reachability.',(body,data)=>{
   const hosts=values(data.hosts);
   body.append(InventoryTable([['Host',row=>routeLink(row.name,'/hosts/'+encodeURIComponent(row.name))],['Controller address',row=>row.url||'Reverse tunnel'],['Pinned fingerprint',row=>hashBadge(row.fingerprint,{length:12})]],this.identity?hosts.filter(host=>host.name===this.identity):hosts,{emptyTitle:'No enrolled fleet servers yet',emptyDescription:'This controller manages its local host. Enroll a worker server below.'}));
   if(!this.identity){
    body.append(element('h3','subheading','Add a fleet server'),this.buildHostEnrollForm());
   }
  });
  if(this.identity){
   this.section('host','Host connection','Authenticated state retrieved through the controller’s fleet connection.',(body,data)=>body.append(Facts([['Reachability','Connected'],['Hostname',data.hostname],['Generation',data.generation]])));
   this.root.append(this.command('Inspect workloads on this host',['list'],'Commands target this enrolled host through the selected controller.',this.identity),this.command('Inspect host runtime',['doctor'],'Read runtime health for this specific host.',this.identity));
  }else{
   const cli=element('details','settings-disclosure');
   cli.append(element('summary','','Terminal commands (CLI)'));
   const cliBody=element('div','panel-body');
   cliBody.append(this.command('Inspect local workloads',['list']),this.command('Inspect local runtime',['doctor']),this.command('Enroll a server',['hosts','enroll','HOST_NAME','--url','https://HOST:PORT','--fingerprint','SHA256_FINGERPRINT'],'Verify the server fingerprint in your trusted terminal before enrolling it.'));
   cli.append(cliBody);
   this.root.append(cli);
  }
 }
 recovery(){
  const resource=new URLSearchParams(location.search).get('resource');
  if(resource)this.root.append(element('p','notice',`Showing backup and job records for ${resource}.`));
  const policiesHost=element('div'),jobsHost=element('div'),backupsHost=element('div'),destsHost=element('div');
  const policyRows=this.results.policies?.status==='fulfilled'?values(this.results.policies.value?.policies).filter(row=>!resource||row.resource===resource):[];
  const jobRows=this.results.jobs?.status==='fulfilled'?values(this.results.jobs.value?.jobs).filter(row=>!resource||row.source===resource):[];
  const backupRows=this.results.backups?.status==='fulfilled'?values(this.results.backups.value?.backups).filter(row=>!resource||row.name===resource):[];
  const destRows=this.results.destinations?.status==='fulfilled'?(this.results.destinations.value?.destinations||[]):[];

  this.section('policies','Backup policies','Schedule, retention and the next run for each configured resource.',(body,data)=>{
   const policies=values(data.policies).filter(row=>!resource||row.resource===resource);
   body.append(InventoryTable([['Policy',row=>row.name],['Resource',row=>resourceLink(row.resource)],['State',row=>state(row.enabled?'enabled':'disabled')],['Interval',row=>duration(row.everySeconds)],['Retention',row=>`${row.retain} copies`],['Next run',row=>row.enabled?humanTime(row.nextRun):'Disabled']],policies,{emptyTitle:'No matching backup policies',emptyDescription:'Schedules are configured and approved through the CLI.'}));
   const points=values(data.points).filter(row=>!resource||row.source===resource);
   body.append(element('h3','subheading','Verified offsite recovery points'),InventoryTable([['Source',row=>resourceLink(row.source)],['Destination',row=>row.destination],['Verification',row=>state(row.verified?'verified':'unverified')],['Created',row=>humanTime(row.createdAt)]],points,{emptyTitle:'No verified recovery points',emptyDescription:'Verified points appear after a backup and native restore test complete.'}));
   body.append(this.command('Configure recurring backups',['backup','policy','POLICY_NAME','--resource',resource||'RESOURCE','--destination','DESTINATION','--every','24h','--retain','7']),this.command('Inspect backup policies',['backup','list']));
  },policiesHost);
  this.section('jobs','Recovery and upgrade jobs','Inspect retained phases and failures before retrying any mutation.',(body,data)=>body.append(InventoryTable([
   ['Job',row=>routeLink(row.id,'/recovery/'+encodeURIComponent(row.id))],['Kind',row=>row.kind],['Source',row=>resourceLink(row.source)],['Target',row=>row.target?.name||'—'],['Status',row=>state(row.status)],['Phase',row=>row.phase],
  ],values(data.jobs).filter(row=>!resource||row.source===resource),{emptyTitle:'No matching recovery jobs',emptyDescription:'Backup runs, imports and upgrades appear here once requested.'})),jobsHost);
  this.section('backups','Native backup receipts','Metadata only; backup downloads and restores require explicit CLI approval.',(body,data)=>body.append(InventoryTable([['Backup ID',row=>hashBadge(row.id)],['Resource',row=>resourceLink(row.name)],['Engine',row=>row.type],['Created',row=>humanTime(row.createdAt)]],values(data.backups).filter(row=>!resource||row.name===resource),{emptyTitle:'No matching backup receipts',emptyDescription:'Completed native resource backups appear here.'})),backupsHost);
  this.section('destinations','Backup destinations','Configured storage identities; credential values are never displayed.',(body,data)=>body.append(InventoryTable([['Destination',row=>row.id],['Bucket',row=>row.bucket],['Region',row=>row.region],['Endpoint',row=>row.endpoint]],data.destinations||[],{emptyTitle:'No backup destination configured',emptyDescription:'Configure recovery storage on the controller before creating a policy.'})),destsHost);

  const tabs=Tabs([
   {id:'policies',label:'Policies & points',count:policyRows.length,panel:policiesHost},
   {id:'jobs',label:'Jobs',count:jobRows.length,panel:jobsHost},
   {id:'backups',label:'Backups',count:backupRows.length,panel:backupsHost},
   {id:'destinations',label:'Destinations',count:destRows.length,panel:destsHost},
  ],{active:this.activeTab,onChange:tab=>this.setTab(tab),ariaLabel:'Recovery sections'});
  this.root.append(tabs.node);
 }
 job(){
  this.section('job','Recovery job','A retained execution receipt, including its current phase and any failure.',(body,data)=>{
   body.append(Facts([['Job ID',hashBadge(data.id)],['Kind',data.kind],['Status',data.status],['Phase',data.phase],['Source',data.source],['Target',data.target?.name],['Destination',data.destination],['Policy',data.policy],['Created',humanTime(data.createdAt)],['Failure',data.error||'None reported']]));
   body.append(LinkList([{label:'Source: '+data.source,path:'/resources/'+encodeURIComponent(data.source)}]));
   if(data.evidence)body.append(element('h3','subheading','Verification evidence'),Facts([['Engine',data.evidence.engine],['Version',data.evidence.version],['Content digest',hashBadge(data.evidence.digest,{length:12})]]));
  });
  this.root.append(this.command('Follow this job',['backup','job',this.identity,'--watch']),...(this.results.job?.value?.kind==='upgrade'?[this.command('Inspect upgrade state',['resource','upgrade-status',this.identity])]:[]));
 }
 access(){
  const clientsHost=element('div');
  const grantsHost=element('div');
  const approvalHost=element('div');

  const clientRows=this.results.clients?.status==='fulfilled'?(this.results.clients.value?.clients||[]):[];
  const grantRows=this.results.grants?.status==='fulfilled'?values(this.results.grants.value?.authorizations):[];

  const clientTypeLabel=row=>row.type==='oauth_agent'?'OAuth Agent':row.type==='api_key'?'API Key':'CLI Device';
  this.section('clients','Devices, API keys & OAuth agents','Enrolled CLI devices, SDK API keys, and connected OAuth agents.',(body,data)=>{
   const revokeFeedback=element('div','proposal-feedback');revokeFeedback.hidden=true;
   body.append(InventoryTable([
    ['Name',row=>row.name],
    ['Type',row=>element('span','workload-type',clientTypeLabel(row))],
    ['Client ID',row=>hashBadge(row.id)],
    ['Authentication',row=>row.type==='oauth_agent'?'OAuth 2.0 Bearer':row.publicKey?'Device signature':'Legacy bearer'],
    ['State',row=>state(row.revoked?'revoked':'active')],
    ['Action',row=>{
     if(row.revoked)return element('span','muted','Revoked');
     const btn=Button({label:'Revoke',onClick:()=>{
      this.submitProposal({endpoint:'/api/access/clients/'+encodeURIComponent(row.id)+'/revoke',payload:{},feedback:revokeFeedback,submitButton:btn,successMessage:`Revoked "${row.name}".`});
     }});
     return btn;
    }],
   ],data.clients||[],{emptyTitle:'No enrolled devices'}));
   body.append(revokeFeedback);
   const activeClients=(data.clients||[]).filter(row=>!row.revoked);
   if(activeClients.length){
    const cli=element('details','settings-disclosure');
    cli.append(element('summary','','Revoke from the CLI'));
    const cliBody=element('div','panel-body');
    for(const row of activeClients)cliBody.append(this.command('Revoke '+row.name,['clients','revoke',row.id],'Inspect the device identity before revoking it in your terminal.'));
    cli.append(cliBody);
    body.append(cli);
   }
  },clientsHost);

  this.section('grants','Authorization windows','Scoped permissions, expiration, and usage budgets across devices, API keys, and OAuth agents.',(body,data)=>{
   const grantFeedback=element('div','proposal-feedback');grantFeedback.hidden=true;
   const grantTargets=row=>{
    const parts=[];
    if(row.apps?.length)parts.push(row.apps.join(', '));
    if(row.swarmId&&row.swarmId!=='default')parts.push('swarm:'+(this.context.swarmLabel?this.context.swarmLabel(row.swarmId):row.swarmId));
    if(row.appPrefix)parts.push(`prefix:${row.appPrefix}* (max ${row.maxApps})`);
    return parts.join(' · ')||(row.scope==='all'?'All resources':'Controller-wide');
   };
   const grantState=row=>{
    if(row.revoked)return 'revoked';
    if(!row.noExpiry&&row.expiresAt&&row.expiresAt<Date.now())return 'expired';
    if(row.scope!=='all'&&!row.unlimitedUses&&row.uses>=row.maxUses)return 'exhausted';
    return 'active';
   };
   body.append(InventoryTable([
    ['Grant',row=>hashBadge(row.id)],
    ['Client',row=>hashBadge(row.device)],
    ['Role / Scope',row=>row.preset?`${row.preset} (${row.scope})`:row.scope],
    ['Targets',grantTargets],
    ['Usage',row=>row.scope==='all'||row.unlimitedUses?`${row.uses} / Unlimited`:`${row.uses} / ${row.maxUses}`],
    ['Expires',row=>row.scope==='all'||row.noExpiry||!row.expiresAt?'Never':humanTime(row.expiresAt)],
    ['State',row=>state(grantState(row))],
    ['Action',row=>{
     if(row.revoked)return element('span','muted','Revoked');
     const btn=Button({label:'Revoke',onClick:()=>{
      this.submitProposal({endpoint:'/api/access/authorizations/'+encodeURIComponent(row.id)+'/revoke',payload:{},feedback:grantFeedback,submitButton:btn,successMessage:`Authorization ${row.id.slice(0,8)} revoked.`});
     }});
     return btn;
    }],
   ],values(data.authorizations),{emptyTitle:'No authorization windows',emptyDescription:'Generate an API key in the Generate credential tab or grant a bounded deployment window from a trusted terminal.'}));
   body.append(grantFeedback,this.command('Inspect authorization windows',['authorizations','list']));
  },grantsHost);

  this.section('approval','Human approval','Enrollment provides a device identity. Protected actions require independent hardware approval.',(body,data)=>body.append(Facts([['Required',data.humanApprovalRequired?'Yes':'Not reported'],['Approver enrolled',data.enrolled?'Yes':'No'],['Method',data.method]])),approvalHost);

  const tabs=Tabs([
   {id:'clients',label:'Devices & keys',count:clientRows.length,panel:clientsHost},
   {id:'grants',label:'Authorization windows',count:grantRows.length,panel:grantsHost},
   {id:'generate',label:'Generate credential',panel:this.buildTokenGeneratorPanel()},
   {id:'approval',label:'Human approval',panel:approvalHost},
   ...(this.results.appAccess?.status==='fulfilled'?[{id:'app-access',label:'App access',panel:buildAppAccessPanel(this.proposalContext(),{apps:this.results.appAccess.value?.apps||[]})}]:[]),
  ],{active:this.activeTab,onChange:tab=>this.setTab(tab),ariaLabel:'Access sections'});
  this.root.append(tabs.node);
 }
 buildTokenGeneratorPanel(){
  const panel=Panel('Generate API key or scoped CLI token','Create a least-privilege credential for an SDK, CI pipeline, coding agent, or another machine in one owner-approved step.');
  const presets=this.results.presets?.status==='fulfilled'&&Array.isArray(this.results.presets.value?.presets)?this.results.presets.value.presets:[
   {name:'read-only',label:'Read-only monitor',description:'Inspect apps, logs, metrics, swarms, and Fused status without mutations.'},
   {name:'app-deployer',label:'App deployer',description:'Deploy, restart, and inspect logs for scoped apps.'},
   {name:'fused-deployer',label:'Minion & Fused deployer',description:'Deploy Minion/Fused apps, manage volumes and cron jobs, and bind Fused credentials.'},
   {name:'swarm-operator',label:'Swarm operator',description:'Deploy, scale, rollback, and control lifecycle for apps inside a swarm.'},
   {name:'sandbox-agent',label:'Sandbox agent',description:'Create, deploy, and manage prefixed sandbox apps up to a cap.'},
   {name:'fleet-admin',label:'Fleet admin',description:'Enroll and revoke worker servers on this controller.'},
  ];
  const allPresets=[...presets,{name:'all',label:'Full admin (All access)',description:'Unrestricted controller administration including settings, Fused Engine URL, and secrets.'}];
  const form=element('form','inline-form token-create-form');
  const grid=element('div','token-form-grid');
  const field=(labelText,ctrl)=>{const wrap=element('label','field-label');wrap.append(element('span','',labelText),ctrl);return wrap;};
  const nameInput=element('input','filter-input');nameInput.name='name';nameInput.placeholder='ci-minion-deployer';nameInput.required=true;nameInput.autocomplete='off';
  const typeSelect=element('select','filter-input');typeSelect.name='type';
  for(const [val,lbl]of[['api_key','API Key (SDK / automation)'],['cli','Scoped CLI Device (multi-machine)']])typeSelect.append(Object.assign(element('option','',lbl),{value:val}));
  const presetSelect=element('select','filter-input');presetSelect.name='preset';
  for(const p of allPresets){const opt=Object.assign(element('option','',`${p.label||p.title||p.name} (${p.name})`),{value:p.name});if(p.name==='fused-deployer')opt.selected=true;presetSelect.append(opt);}
  const expirySelect=element('select','filter-input');expirySelect.name='expiry';
  for(const [val,lbl]of[['3600','1 hour'],['86400','24 hours'],['604800','7 days'],['2592000','30 days'],['7776000','90 days'],['31536000','1 year'],['none','No expiry (until revoked)']])expirySelect.append(Object.assign(element('option','',lbl),{value:val,selected:val==='2592000'}));
  const usesSelect=element('select','filter-input');usesSelect.name='uses';
  for(const [val,lbl]of[['20','20 uses'],['100','100 uses'],['1000','1,000 uses'],['unlimited','Unlimited uses']])usesSelect.append(Object.assign(element('option','',lbl),{value:val,selected:val==='unlimited'}));
  const appsInput=element('input','filter-input');appsInput.name='apps';appsInput.placeholder='minion-app, api (comma-separated)';appsInput.autocomplete='off';
  const swarmInput=element('input','filter-input');swarmInput.name='swarm';swarmInput.placeholder='optional swarm name';swarmInput.autocomplete='off';
  const prefixInput=element('input','filter-input');prefixInput.name='appPrefix';prefixInput.placeholder='agent- (ends with -)';prefixInput.autocomplete='off';
  const maxAppsInput=element('input','filter-input');maxAppsInput.name='maxApps';maxAppsInput.type='number';maxAppsInput.min='1';maxAppsInput.max='20';maxAppsInput.value='5';
  const secretsInput=element('input','filter-input');secretsInput.name='secrets';secretsInput.placeholder='optional secret names';secretsInput.autocomplete='off';
  grid.append(
   field('Credential name',nameInput),
   field('Credential type',typeSelect),
   field('Purpose preset',presetSelect),
   field('Expiry',expirySelect),
   field('Usage limit',usesSelect),
   field('Target apps',appsInput),
   field('Or target swarm',swarmInput),
   field('Or sandbox prefix',prefixInput),
   field('Max sandbox apps',maxAppsInput),
   field('Allowed secrets',secretsInput),
  );
  const presetDesc=element('p','muted','');
  const scopedControls=[expirySelect,usesSelect,appsInput,swarmInput,prefixInput,maxAppsInput,secretsInput];
  const updateDesc=()=>{
   const found=allPresets.find(p=>p.name===presetSelect.value);
   presetDesc.textContent=found?found.description:'';
   const isAll=presetSelect.value==='all';
   for(const ctrl of scopedControls)ctrl.disabled=isAll;
  };
  presetSelect.addEventListener('change',updateDesc);
  updateDesc();
  const submit=Button({label:'Generate scoped credential',variant:'primary'});submit.type='submit';
  const actions=element('div','inline-form-actions');actions.append(submit);
  const feedback=element('div','proposal-feedback');feedback.hidden=true;
  const issuedBox=element('div','issued-credential-box');issuedBox.hidden=true;
  const renderIssued=result=>{
   if(!result?.credential){issuedBox.hidden=true;return;}
   const sdkJson=JSON.stringify({controllerUrl:result.controllerUrl,credential:result.credential,clientId:result.clientId},null,2);
   const safeName=(result.name||'device').replace(/[^a-zA-Z0-9._-]/g,'-').replace(/^-+/,'')||'device';
   const cliCmd=`hostlier connect ${shellArgument(result.controllerUrl)} --name ${shellArgument(safeName)} --credential-stdin < hostlier-credential.json`;
   issuedBox.hidden=false;
   issuedBox.replaceChildren();
   const copyBtn=(label,value)=>Button({label,onClick:e=>{navigator.clipboard?.writeText(value);e.currentTarget.textContent='Copied';setTimeout(()=>{e.currentTarget.textContent=label;},1500);}});
   const dismissBtn=Button({label:'Dismiss',onClick:()=>{this.lastIssuedToken=null;issuedBox.hidden=true;}});
   const sdkActions=element('div','inline-form-actions');sdkActions.append(copyBtn('Copy SDK JSON',sdkJson));
   const cliActions=element('div','inline-form-actions');cliActions.append(copyBtn('Copy CLI connect command',cliCmd),dismissBtn);
   issuedBox.append(
    element('strong','',`One-time credential for "${result.name}" (save now)`),
    element('p','muted','Save as hostlier-credential.json with 0600 permissions (used by Cloud SDKs and CLI import):'),
    element('pre','code-block',sdkJson),
    sdkActions,
    element('p','muted','To install on another device or agent CLI without putting the secret in shell history:'),
    element('pre','code-block',cliCmd),
    cliActions,
   );
  };
  if(this.lastIssuedToken)renderIssued(this.lastIssuedToken);
  form.append(grid,presetDesc,actions,feedback,issuedBox);
  form.addEventListener('submit',event=>{
   event.preventDefault();
   const split=v=>v.split(',').map(s=>s.trim()).filter(Boolean);
   const preset=presetSelect.value;
   const payload={name:nameInput.value.trim(),type:typeSelect.value};
   if(preset&&preset!=='all'){
    payload.preset=preset;
    const apps=split(appsInput.value),secrets=split(secretsInput.value),swarm=swarmInput.value.trim(),appPrefix=prefixInput.value.trim();
    if(apps.length)payload.apps=apps;
    if(swarm)payload.swarm=swarm;
    if(appPrefix){payload.appPrefix=appPrefix;payload.maxApps=Number(maxAppsInput.value)||5;}
    if(secrets.length)payload.secrets=secrets;
    if(expirySelect.value==='none')payload.noExpiry=true;else payload.durationSeconds=Number(expirySelect.value);
    if(usesSelect.value==='unlimited')payload.unlimitedUses=true;else payload.maxUses=Number(usesSelect.value);
   }
   this.submitProposal({
    endpoint:'/api/access/tokens',payload,feedback,submitButton:submit,
    successMessage:`Credential "${payload.name}" issued. Copy it now — it will not be shown again.`,
    onSuccess:result=>{
     nameInput.value='';
     if(result?.credential){this.lastIssuedToken=result;renderIssued(result);}
    },
   });
  });
  panel.content.append(form);
  return panel.node;
 }
 settings(){
  const snapshot=this.context.snapshot?.();
  const generalHost=element('div');
  const secretsHost=element('div');
  const cliHost=element('div');

  // Compact horizontal Controller diagnostics bar (avoids a huge card for small health data).
  const diagPanel=this.section('doctor','Controller diagnostics','Runtime health checks reported by this controller.',(body,data)=>{
   const rows=(data.checks||[]).map(check=>[check.name,check.ok?'Available':'Unavailable',check.ok]);
   function collect(object,prefix=''){for(const[key,value]of Object.entries(object||{})){if(typeof value==='boolean')rows.push([prefix+key,value?'Available':'Unavailable',value]);else if(value&&typeof value==='object'&&!Array.isArray(value))collect(value,prefix+key+' / ');}}collect(data);
   const bar=element('div','diagnostic-compact-row');
   const summary=element('div','diagnostic-summary-inline');
   const b=StatusBadge();b.update(data.ready===false?'Attention':'Ready',data.ready===false?'attention':'active');
   summary.append(b.node);
   const hostMeta=[snapshot?.hostname,snapshot?.runtime?`${snapshot.runtime} runtime`:null].filter(Boolean).join(' · ');
   if(hostMeta)summary.append(element('span','muted',hostMeta));
   bar.append(summary);
   if(rows.length){
    const checks=element('div','diagnostic-checks');
    for(const [name,statusText,ok] of rows){
     const chip=element('span','diagnostic-check');
     chip.dataset.ok=String(Boolean(ok));
     const dot=element('span','diagnostic-check-dot');dot.setAttribute('aria-hidden','true');
     chip.append(dot,element('span','diagnostic-check-name',name),element('span','diagnostic-check-state',statusText));
     checks.append(chip);
    }
    bar.append(checks);
   }else{
    bar.append(element('span','muted','Diagnostics returned. Run hostlier doctor for detailed runtime output.'));
   }
   body.append(bar);
  },generalHost);
  diagPanel.node.classList.add('diagnostic-compact-panel');

  // Allowed domains with compact wrapped domain chips instead of a bloated single-column table.
  const domainPanel=this.section('domains','Allowed domains','Public route domains authorized for apps on this controller.',(body,data)=>{
   const domains=data.domains||[];
   const form=element('form','inline-form domain-add-form');
   form.noValidate=true;
   const input=element('input','filter-input');input.name='domain';input.placeholder='apps.example.com';input.autocomplete='off';input.setAttribute('aria-label','Domain name');
   const submit=Button({label:'Add domain',variant:'primary'});submit.type='submit';
   const feedback=element('div','proposal-feedback');feedback.hidden=true;
   const row=element('div','inline-form-row');row.append(input,submit);
   form.append(row,feedback);
   form.addEventListener('submit',event=>{
    event.preventDefault();
    const domain=input.value.trim();
    if(!domain){
     feedback.hidden=false;feedback.className='proposal-feedback is-error';
     feedback.replaceChildren(element('p','','Enter a domain name such as apps.example.com.'));
     input.focus();
     return;
    }
    this.submitProposal({
     endpoint:'/api/settings/domains',payload:{domain},feedback,submitButton:submit,
     successMessage:`Domain "${domain}" added.`,
     onSuccess:()=>{input.value='';},
    });
   });
   body.append(form);
   if(domains.length){
    const chips=element('div','domain-chips');
    for(const domain of domains){
     const chip=element('div','domain-chip');
     const nameWrap=element('span','domain-chip-name');
     nameWrap.append(Icon('globe'),element('span','',domain));
     const copyBtn=element('button','domain-chip-copy','Copy');
     copyBtn.type='button';
     copyBtn.setAttribute('aria-label',`Copy ${domain}`);
     copyBtn.addEventListener('click',()=>{
      navigator.clipboard?.writeText(domain);
      text(copyBtn,'Copied');
      setTimeout(()=>text(copyBtn,'Copy'),1400);
     });
     const removeBtn=element('button','domain-chip-remove','×');
     removeBtn.type='button';
     removeBtn.title=`Remove ${domain}`;
     removeBtn.setAttribute('aria-label',`Remove ${domain}`);
     removeBtn.addEventListener('click',()=>{
      this.submitProposal({
       endpoint:'/api/settings/domains/remove',payload:{domain},feedback,submitButton:removeBtn,
       successMessage:`Domain "${domain}" removed.`,
      });
     });
     chip.append(nameWrap,copyBtn,removeBtn);
     chips.append(chip);
    }
    body.append(chips);
   }else{
    body.append(EmptyState('No domains configured','Add a domain above to enable public routes for your applications.','globe'));
   }
  },generalHost);
  const domainCount=(this.results.domains?.status==='fulfilled'?(this.results.domains.value?.domains||[]):[]).length;
  if(domainCount)domainPanel.node.querySelector('.panel-heading h2')?.append(element('span','count',String(domainCount)));

  // Secret references in its own dedicated tab (with Swarm column + link to /secrets).
  const secretRows=this.results.secrets?.status==='fulfilled'?(this.results.secrets.value?.secrets||[]):[];
  this.section('secrets','Secret references','Secret names, swarm scopes, and active revisions. Encrypted values never enter the dashboard.',(body,data)=>{
   const secrets=data.secrets||[];
   body.append(renderSecretsTable(secrets,{showSwarm:true}));
   const footer=element('div','panel-footer-actions');
   footer.append(routeLink('Manage secrets by swarm →','/secrets'));
   body.append(footer);
  },secretsHost);

  // CLI reference tab.
  const cliPanel=Panel('Terminal commands (CLI)','Run these in your local terminal to manage controller settings and secrets.');
  cliPanel.content.append(
   this.command('Inspect controller',['doctor']),
   this.command('Add a route domain',['domains','add','DOMAIN']),
   this.command('Store or rotate a secret',['secret','set','SECRET_NAME','--stdin'],'Read the value securely in your terminal. Never put secret values in command arguments.'),
   this.command('Create a swarm',['swarm','create','SWARM_NAME'])
  );
  cliHost.append(cliPanel.node);

  const tabs=Tabs([
   {id:'general',label:'General',panel:generalHost},
   {id:'fused',label:'Fused Engine',panel:this.buildFusedPanel()},
   {id:'secrets',label:'Secret references',count:secretRows.length,panel:secretsHost},
   {id:'cli',label:'CLI commands',panel:cliHost},
  ],{active:this.activeTab,onChange:tab=>this.setTab(tab),ariaLabel:'Settings sections'});
  this.root.append(tabs.node);
 }
 buildFusedPanel(){
  const panel=Panel('Fused Engine & account','Link this controller to a Fused Engine so deployed Fused / Minion apps can call external APIs through Engine credential buckets without storing provider API keys on this host.');
  const fusedData=this.results.fused?.status==='fulfilled'?this.results.fused.value:null;
  const currentEngine=fusedData?.engineUrl||'https://eng.usefused.com';
  const connections=fusedData?.connections||{};

  // Admin-only Engine URL form.
  const cfgForm=element('form','inline-form fused-config-form');
  const engineInput=element('input','filter-input');engineInput.name='engineUrl';engineInput.value=currentEngine;engineInput.placeholder='https://eng.usefused.com';engineInput.autocomplete='off';engineInput.setAttribute('aria-label','Fused Engine URL');
  const saveBtn=Button({label:'Save Engine URL (Admin)',variant:'primary'});saveBtn.type='submit';
  const cfgFeedback=element('div','proposal-feedback');cfgFeedback.hidden=true;
  const cfgRow=element('div','inline-form-row');cfgRow.append(engineInput,saveBtn);
  cfgForm.append(element('h3','subheading','Fused Engine origin'),element('p','muted','Only a controller admin (owner passkey or full-access login) can change which Fused Engine origin this controller talks to.'),cfgRow,cfgFeedback);
  cfgForm.addEventListener('submit',event=>{
   event.preventDefault();
   const engineUrl=engineInput.value.trim();
   this.submitProposal({endpoint:'/api/fused/config',payload:{engineUrl},feedback:cfgFeedback,submitButton:saveBtn,successMessage:`Fused Engine URL updated to ${engineUrl||'default (https://eng.usefused.com)'}.`});
  });
  panel.content.append(cfgForm);

  // Connected accounts table & 1-click connect form.
  const rows=Object.entries(connections).map(([name,item])=>({name,...item}));
  const connFeedback=element('div','proposal-feedback');connFeedback.hidden=true;
  const connectForm=element('form','inline-form fused-connect-form');
  const connName=element('input','filter-input');connName.name='name';connName.value='default';connName.placeholder='default';connName.autocomplete='off';connName.setAttribute('aria-label','Connection name');
  const connLabel=element('label','field-label');
  connLabel.append(element('span','','Connection name'),element('span','field-hint','Local alias stored on this controller (e.g. default or work) so you can link one or more Fused accounts.'),connName);
  const connectBtn=Button({label:'Connect Fused account',variant:'primary'});connectBtn.type='submit';
  const connectRow=element('div','inline-form-row inline-form-row--end');connectRow.append(connLabel,connectBtn);
  const renderPendingFused=pending=>{
   if(!pending?.authorizationUrl)return;
   let safeAuthUrl=null;
   try{
    const parsed=new URL(pending.authorizationUrl);
    const isLoopback=parsed.protocol==='http:'&&['127.0.0.1','localhost','[::1]'].includes(parsed.hostname);
    if((parsed.protocol==='https:'||isLoopback)&&!parsed.username&&!parsed.password)safeAuthUrl=parsed.href;
   }catch{}
   if(!safeAuthUrl)return;
   connFeedback.hidden=false;
   connFeedback.replaceChildren();
   connFeedback.className='proposal-feedback is-pending';
   const link=element('a','button button-primary','Open Fused sign-in & authorize ↗');
   link.href=safeAuthUrl;link.target='_blank';link.rel='noopener noreferrer';
   const dismiss=Button({label:'Dismiss',onClick:()=>{this.pendingFusedAuth=null;connFeedback.hidden=true;}});
   const pendingActions=element('div','proposal-pending-actions');pendingActions.append(link,dismiss);
   connFeedback.append(element('p','',`Complete Fused sign-in in your browser for connection "${pending.name}". After authorizing, return here.`),pendingActions);
  };
  if(this.pendingFusedAuth)renderPendingFused(this.pendingFusedAuth);
  connectForm.append(
   element('h3','subheading','Fused account connections'),
   element('p','muted','Named OAuth connections encrypted on this controller. Connecting a Fused account lets Hostlier mint and rotate scoped execution tokens for your Fused/Minion apps automatically.'),
   connectRow,
   connFeedback
  );
  connectForm.addEventListener('submit',event=>{
   event.preventDefault();
   const name=connName.value.trim()||'default';
   this.submitProposal({
    endpoint:'/api/fused/connect',payload:{name},feedback:connFeedback,submitButton:connectBtn,
    successMessage:`Fused authorization ready for "${name}".`,
    onSuccess:result=>{
     if(result?.authorizationUrl){this.pendingFusedAuth={name,authorizationUrl:result.authorizationUrl};renderPendingFused(this.pendingFusedAuth);}
    },
   });
  });
  panel.content.append(connectForm);
  if(rows.length){
   panel.content.append(InventoryTable([
    ['Connection',row=>row.name],
    ['Engine URL',row=>row.engineUrl||'—'],
    ['Status',row=>state(row.status==='connected'?'active':row.status)],
    ['Buckets',row=>String((row.buckets||[]).length)],
    ['Expires',row=>row.expiresAt?humanTime(row.expiresAt):'—'],
    ['Action',row=>{
     const btn=Button({label:'Disconnect',onClick:()=>{
      this.submitProposal({endpoint:'/api/fused/disconnect',payload:{name:row.name},feedback:connFeedback,submitButton:btn,successMessage:`Disconnected Fused connection "${row.name}".`});
     }});
     return btn;
    }],
   ],rows));
  }else{
   panel.content.append(EmptyState('No Fused account connected','Click "Connect Fused account" above to link a Fused account to this controller via OAuth.'));
  }
  return panel.node;
 }
}
