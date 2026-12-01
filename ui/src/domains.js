import {Button,EmptyState,Icon,StatusBadge,text} from './components.js';
import {element,routeLink,Panel,Facts,CommandCard,LinkList,InventoryTable,humanTime,values} from './primitives.js';
import {formatBytes,formatCpu,formatDuration,formatPercent,hashBadge,imageNode,UsageBar} from './format.js';
import {extractNodeSummary} from './metrics.js';
import {renderWorkflowsInventory,renderWorkflowDetail} from './workloads.js';

const state=value=>{const badge=StatusBadge();badge.update(value||'Unknown',['failed','interrupted','revoked','expired','unavailable'].includes(value)?'attention':['running','ready','succeeded','active','verified'].includes(value)?'active':'default');return badge.node;};
const resourceLink=name=>name?routeLink(name,'/resources/'+encodeURIComponent(name)):'—';
const duration=seconds=>seconds>=86400?`${seconds/86400} days`:seconds>=3600?`${seconds/3600} hours`:`${seconds||0} seconds`;

// Domain views read independent sections so an unavailable feature never looks like an empty inventory.
export class DomainView {
 constructor(root,page,identity,context){this.root=root;this.page=page;this.identity=identity;this.context=context;this.nextRead=0;this.results={};this.signature=null;this.approvalTimers=new Set();this.workflowFilter={kind:'all',status:'all'};root.append(EmptyState('Loading '+(page==='recovery'?'recovery':page),'Reading the controller’s inventory.'));}
 get definitions(){
  if(this.page==='overview')return {resources:'/api/resources',hosts:'/api/hosts',jobs:'/api/recovery/jobs'};
  if(this.page==='workflows')return this.identity?{run:'/api/workflows/'+encodeURIComponent(this.identity),history:'/api/workflows/'+encodeURIComponent(this.identity)+'/history'}:{runs:'/api/workflows',packages:'/api/packages'};
  if(this.page==='resources')return this.identity?{resource:'/api/resources/'+encodeURIComponent(this.identity),logs:'/api/resources/'+encodeURIComponent(this.identity)+'/logs'}:{resources:'/api/resources'};
  if(this.page==='hosts')return this.identity?{hosts:'/api/hosts',host:'/api/hosts/'+encodeURIComponent(this.identity)}:{hosts:'/api/hosts',metrics:'/api/observability?signal=metrics&limit=200',capabilities:'/api/controller/capabilities'};
  if(this.page==='recovery')return this.identity?{job:'/api/recovery/'+encodeURIComponent(this.identity)}:{policies:'/api/recovery/policies',backups:'/api/recovery/backups',jobs:'/api/recovery/jobs',destinations:'/api/recovery/destinations'};
  if(this.page==='access')return {clients:'/api/access/clients',grants:'/api/access/authorizations',approval:'/api/access/approval',presets:'/api/access/presets'};
  return {domains:'/api/settings/domains',secrets:'/api/settings/secrets',doctor:'/api/settings/doctor',fused:'/api/fused'};
 }
 async refresh(){
  if(Date.now()<this.nextRead)return;this.nextRead=Date.now()+15000;
  const definitions=Object.entries(this.definitions);const results=await Promise.allSettled(definitions.map(([,path])=>this.context.api(path)));
  if(!this.context.current())return;
  const retrying=[];
  definitions.forEach(([key],index)=>{const result=results[index];if(result.status==='rejected'){retrying.push(key);if(this.results[key]?.status==='fulfilled')return;}this.results[key]=result;});
  const signature=JSON.stringify(Object.entries(this.results).map(([key,result])=>[key,result.status,result.status==='fulfilled'?result.value:result.reason?.message]));
  if(signature!==this.signature){this.signature=signature;this.render();}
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
 // Propose a controller-validated mutation through /v1/approvals, execute immediately if pre-authorized,
 // or show passkey/CLI review details and poll until approved.
 async submitProposal({endpoint,payload,feedback,submitButton,successMessage,onSuccess}){
  submitButton.disabled=true;
  feedback.hidden=false;feedback.className='proposal-feedback';
  feedback.replaceChildren(element('p','muted','Submitting request to controller…'));
  try{
   const approval=await this.context.api(endpoint,payload);
   if(!this.context.current())return;
   if(approval.status==='approved'){
    const result=await this.context.api('/api/approvals/'+encodeURIComponent(approval.id)+'/execute',{});
    if(!this.context.current())return;
    feedback.className='proposal-feedback is-success';
    feedback.replaceChildren(element('p','',successMessage));
    submitButton.disabled=false;
    onSuccess?.(result);
    this.nextRead=0;this.refresh();
    return;
   }
   this.showPendingApproval(approval,{feedback,submitButton,successMessage,onSuccess});
  }catch(error){
   if(!this.context.current())return;
   feedback.className='proposal-feedback is-error';
   feedback.replaceChildren(element('p','',error.message||'Request failed'));
   submitButton.disabled=false;
  }
 }
 showPendingApproval(approval,{feedback,submitButton,successMessage,onSuccess}){
  feedback.className='proposal-feedback is-pending';
  feedback.replaceChildren();
  const title=element('div','proposal-pending-head');
  title.append(element('strong','','Approval required'),element('span','hash-chip','Code '+approval.code));
  const detail=element('p','muted','Approve this exact request with your passkey or trusted terminal to apply it. Waiting automatically…');
  feedback.append(title,detail);
  const controllerUrl=(this.context.connection?.()?.url||'').replace(/\/+$/,'');
  const actions=element('div','proposal-pending-actions');
  if(controllerUrl.startsWith('https://')){
   const link=element('a','button button-primary','Approve with passkey ↗');
   link.href=controllerUrl+'/approve?request='+encodeURIComponent(approval.id);
   link.target='_blank';link.rel='noopener noreferrer';
   actions.append(link);
  }
  const cancelBtn=Button({label:'Dismiss',onClick:()=>{cancelled=true;feedback.hidden=true;submitButton.disabled=false;}});
  actions.append(cancelBtn);
  feedback.append(actions);
  let cancelled=false;
  const poll=async()=>{
   if(cancelled||!this.context.current())return;
   try{
    const latest=await this.context.api('/api/approvals/'+encodeURIComponent(approval.id));
    if(cancelled||!this.context.current())return;
    if(latest.status==='approved'){
     const result=await this.context.api('/api/approvals/'+encodeURIComponent(approval.id)+'/execute',{});
     if(!this.context.current())return;
     feedback.className='proposal-feedback is-success';
     feedback.replaceChildren(element('p','',successMessage));
     submitButton.disabled=false;
     onSuccess?.(result);
     this.nextRead=0;this.refresh();
     return;
    }
    if(['rejected','expired','completed'].includes(latest.status)){
     feedback.className='proposal-feedback is-error';
     feedback.replaceChildren(element('p','',`Request ${latest.status}. Submit again if needed.`));
     submitButton.disabled=false;
     return;
    }
   }catch{/* Keep polling until approved, rejected, or dismissed. */}
   const timer=setTimeout(()=>{this.approvalTimers.delete(timer);poll();},1500);
   this.approvalTimers.add(timer);
  };
  const timer=setTimeout(()=>{this.approvalTimers.delete(timer);poll();},1500);
  this.approvalTimers.add(timer);
 }
 render(){
  for(const timer of this.approvalTimers)clearTimeout(timer);
  this.approvalTimers.clear();
  this.root.replaceChildren();const page=this.page;
  if(page==='overview')this.overview();
  else if(page==='workflows')this.workflows();
  else if(page==='resources')this.identity?this.resource():this.resources();
  else if(page==='hosts')this.hosts();
  else if(page==='recovery')this.identity?this.job():this.recovery();
  else if(page==='access')this.access();else this.settings();
  this.root.append(element('p','inventory-freshness',`Synced ${new Date().toLocaleTimeString()} · Live controller stream`));
 }
 workflows(){
  if(this.identity){
   if(this.results.run?.status==='fulfilled'){
    renderWorkflowDetail(this.root,{run:this.results.run.value,history:this.results.history?.status==='fulfilled'?this.results.history.value:[],command:args=>this.context.command(args)});
   }else{
    this.root.append(EmptyState('Workflow run unavailable',this.results.run?.reason?.message||'Could not read workflow run details.'));
   }
   return;
  }
  const runs=this.results.runs?.status==='fulfilled'?this.results.runs.value:[];
  const packages=this.results.packages?.status==='fulfilled'?this.results.packages.value:[];
  if(this.results.runs?.status==='rejected'){
   this.root.append(element('p','notice',this.results.runs.reason?.message||'Workflow runs unavailable on this controller.'));
  }
  renderWorkflowsInventory(this.root,{runs,packages,filter:this.workflowFilter,onFilter:next=>{this.workflowFilter=next;this.render();}});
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
   ['Resource',row=>resourceLink(row.name)],['Engine',row=>row.type],['Recorded state',row=>state(row.status)],['Allocation',row=>[row.spec?.cpu&&`${row.spec.cpu} CPU`,row.spec?.memory,row.spec?.storage&&`${row.spec.storage} storage`].filter(Boolean).join(' · ')||'Default'],['Used by',row=>LinkList((row.dependents||[]).map(name=>({label:name,path:'/deployments/'+encodeURIComponent(name)})))],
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
  this.section('policies','Backup policies','Schedule, retention and the next run for each configured resource.',(body,data)=>{
   const policies=values(data.policies).filter(row=>!resource||row.resource===resource);
   body.append(InventoryTable([['Policy',row=>row.name],['Resource',row=>resourceLink(row.resource)],['State',row=>state(row.enabled?'enabled':'disabled')],['Interval',row=>duration(row.everySeconds)],['Retention',row=>`${row.retain} copies`],['Next run',row=>row.enabled?humanTime(row.nextRun):'Disabled']],policies,{emptyTitle:'No matching backup policies',emptyDescription:'Schedules are configured and approved through the CLI.'}));
   const points=values(data.points).filter(row=>!resource||row.source===resource);
   body.append(element('h3','subheading','Verified offsite recovery points'),InventoryTable([['Source',row=>resourceLink(row.source)],['Destination',row=>row.destination],['Verification',row=>state(row.verified?'verified':'unverified')],['Created',row=>humanTime(row.createdAt)]],points,{emptyTitle:'No verified recovery points',emptyDescription:'Verified points appear after a backup and native restore test complete.'}));
  });
  this.section('jobs','Recovery and upgrade jobs','Inspect retained phases and failures before retrying any mutation.',(body,data)=>body.append(InventoryTable([
   ['Job',row=>routeLink(row.id,'/recovery/'+encodeURIComponent(row.id))],['Kind',row=>row.kind],['Source',row=>resourceLink(row.source)],['Target',row=>row.target?.name||'—'],['Status',row=>state(row.status)],['Phase',row=>row.phase],
  ],values(data.jobs).filter(row=>!resource||row.source===resource),{emptyTitle:'No matching recovery jobs',emptyDescription:'Backup runs, imports and upgrades appear here once requested.'})));
  this.section('backups','Native backup receipts','Metadata only; backup downloads and restores require explicit CLI approval.',(body,data)=>body.append(InventoryTable([['Backup ID',row=>hashBadge(row.id)],['Resource',row=>resourceLink(row.name)],['Engine',row=>row.type],['Created',row=>humanTime(row.createdAt)]],values(data.backups).filter(row=>!resource||row.name===resource),{emptyTitle:'No matching backup receipts',emptyDescription:'Completed native resource backups appear here.'})));
  this.section('destinations','Backup destinations','Configured storage identities; credential values are never displayed.',(body,data)=>body.append(InventoryTable([['Destination',row=>row.id],['Bucket',row=>row.bucket],['Region',row=>row.region],['Endpoint',row=>row.endpoint]],data.destinations||[],{emptyTitle:'No backup destination configured',emptyDescription:'Configure recovery storage on the controller before creating a policy.'})));
  this.root.append(this.command('Configure recurring backups',['backup','policy','POLICY_NAME','--resource',resource||'RESOURCE','--destination','DESTINATION','--every','24h','--retain','7']),this.command('Inspect backup policies',['backup','list']));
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
  this.section('approval','Human approval','Enrollment provides a device identity. Protected actions require independent hardware approval.',(body,data)=>body.append(Facts([['Required',data.humanApprovalRequired?'Yes':'Not reported'],['Approver enrolled',data.enrolled?'Yes':'No'],['Method',data.method]])));
  this.root.append(this.buildTokenGeneratorPanel());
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
   for(const row of (data.clients||[]).filter(row=>!row.revoked))body.append(this.command('Revoke '+row.name,['clients','revoke',row.id],'Inspect the device identity before revoking it in your terminal.'));
  });
  this.section('grants','Authorization windows','Scoped permissions, expiration, and usage budgets across devices, API keys, and OAuth agents.',(body,data)=>{
   const grantFeedback=element('div','proposal-feedback');grantFeedback.hidden=true;
   const grantTargets=row=>{
    const parts=[];
    if(row.apps?.length)parts.push(row.apps.join(', '));
    if(row.swarmId&&row.swarmId!=='default')parts.push('swarm:'+row.swarmId);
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
   ],values(data.authorizations),{emptyTitle:'No authorization windows',emptyDescription:'Generate an API key above or grant a bounded deployment window from a trusted terminal.'}));
   body.append(grantFeedback);
  });
  this.root.append(this.command('Inspect authorization windows',['authorizations','list']));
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
   const cliCmd=`printf '%s\\n' '${JSON.stringify({controllerUrl:result.controllerUrl,credential:result.credential,clientId:result.clientId}).replace(/'/g,"'\\''")}' | hostlier connect ${result.controllerUrl} --name ${(result.name||'device').replace(/[^a-zA-Z0-9._-]/g,'-')} --credential-stdin`;
   issuedBox.hidden=false;
   issuedBox.replaceChildren();
   const copyBtn=(label,value)=>Button({label,onClick:e=>{navigator.clipboard?.writeText(value);e.currentTarget.textContent='Copied';setTimeout(()=>{e.currentTarget.textContent=label;},1500);}});
   const dismissBtn=Button({label:'Dismiss',onClick:()=>{this.lastIssuedToken=null;issuedBox.hidden=true;}});
   const sdkActions=element('div','inline-form-actions');sdkActions.append(copyBtn('Copy SDK JSON',sdkJson));
   const cliActions=element('div','inline-form-actions');cliActions.append(copyBtn('Copy CLI connect command',cliCmd),dismissBtn);
   issuedBox.append(
    element('strong','',`One-time credential for "${result.name}" (save now)`),
    element('p','muted','For Cloud SDKs (save as hostlier-credential.json with 0600 permissions):'),
    element('pre','code-block',sdkJson),
    sdkActions,
    element('p','muted','To install on another device or agent CLI:'),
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
  const connection=this.context.connection?.()||{};
  const profiles=connection.profiles||[];
  const telemetry=snapshot?.telemetry;

  // Balanced 3x2 navigation cards with icons and live status metadata.
  const links=element('div','settings-destinations');
  const cards=[
   {name:'Servers & fleet',path:'/hosts',icon:'server',caption:'Manage local host and enroll workers',meta:snapshot?.runtime||'Controller'},
   {name:'Controller monitoring',path:'/observability',icon:'activity',caption:'Server CPU, memory, disk and logs',meta:telemetry?.fresh?'Live':telemetry?'Idle':''},
   {name:'Workflows & packages',path:'/workflows',icon:'box',caption:'Durable runs, timers and installed packages',meta:''},
   {name:'Access & devices',path:'/access',icon:'shield',caption:'Enrolled devices, passkeys and grants',meta:''},
   {name:'Databases & caches',path:'/resources',icon:'database',caption:'Shared private databases and caches',meta:''},
   {name:'Backups & recovery',path:'/recovery',icon:'restart',caption:'Schedules, recovery points and jobs',meta:''},
  ];
  for(const item of cards){
   const card=item.path?routeLink('',item.path,'settings-destination'):element('button','settings-destination settings-action-card');
   if(!item.path){card.type='button';card.addEventListener('click',item.action);}
   const top=element('div','settings-destination-top');
   const iconWrap=element('span','settings-destination-icon');iconWrap.append(Icon(item.icon));
   top.append(iconWrap);
   if(item.meta)top.append(element('span','kpi-meta',item.meta));
   card.append(top,element('strong','',item.name),element('span','settings-destination-caption',item.caption+(item.path?' →':'')));
   links.append(card);
  }
  this.root.append(links);

  // Open 2-column configuration layout: Allowed Domains (with inline Add form) + Controller Diagnostics.
  const grid=element('div','detail-grid');

  this.section('domains','Allowed domains','Public route domains authorized for apps on this controller.',(body,data)=>{
   const domains=data.domains||[];
   const form=element('form','inline-form domain-add-form');
   const input=element('input','filter-input');input.name='domain';input.placeholder='apps.example.com';input.required=true;input.autocomplete='off';input.setAttribute('aria-label','Domain name');
   const submit=Button({label:'Add domain',variant:'primary'});submit.type='submit';
   const feedback=element('div','proposal-feedback');feedback.hidden=true;
   const row=element('div','inline-form-row');row.append(input,submit);
   form.append(row,feedback);
   form.addEventListener('submit',event=>{
    event.preventDefault();
    const domain=input.value.trim();
    if(!domain)return;
    this.submitProposal({
     endpoint:'/api/settings/domains',payload:{domain},feedback,submitButton:submit,
     successMessage:`Domain "${domain}" added.`,
     onSuccess:()=>{input.value='';},
    });
   });
   body.append(form);
   if(domains.length){
    body.append(InventoryTable([['Domain',row=>row]],domains));
   }else{
    body.append(EmptyState('No domains configured','Add a domain above to enable public routes for your applications.'));
   }
  },grid);

  this.section('doctor','Controller diagnostics','Current runtime health checks reported by this controller.',(body,data)=>{
   const rows=(data.checks||[]).map(check=>[check.name,check.ok?'Available':'Unavailable']);
   function collect(object,prefix=''){for(const[key,value]of Object.entries(object||{})){if(typeof value==='boolean')rows.push([prefix+key,value?'Available':'Unavailable']);else if(value&&typeof value==='object'&&!Array.isArray(value))collect(value,prefix+key+' / ');}}collect(data);
   if(snapshot?.hostname||snapshot?.runtime){
    const meta=element('div','diagnostic-summary-strip');
    const b=StatusBadge();b.update(data.ready===false?'Attention':'Ready',data.ready===false?'attention':'active');
    meta.append(b.node,element('span','muted',[snapshot.hostname,snapshot.runtime?`${snapshot.runtime} runtime`:null].filter(Boolean).join(' · ')));
    body.append(meta);
   }
   body.append(rows.length?Facts(rows):element('p','muted','Diagnostics returned. Run hostlier doctor for detailed runtime output.'));
  },grid);

  this.root.append(grid);

  // Fused Engine URL (admin-only) & Fused account connection.
  this.root.append(this.buildFusedPanel());

  // Secret references stay cleanly visible with shortened revision chips.
  this.section('secrets','Secret references','Secret names and active revisions. Encrypted values never enter the dashboard.',(body,data)=>{
   const secrets=data.secrets||[];
   body.append(InventoryTable([['Secret',row=>row.name],['Revision',row=>hashBadge(row.revision)]],secrets,{emptyTitle:'No secret references',emptyDescription:'Store encrypted secret values through the CLI.'}));
  });

  // Quick fleet server enrollment directly from Settings too.
  const serverPanel=Panel('Add a server','Enroll a worker server into this controller’s fleet, or link another controller profile.');
  serverPanel.content.append(this.buildHostEnrollForm());
  this.root.append(serverPanel.node);

  // Keep CLI reference commands tidy in one disclosure.
  const cli=element('details','settings-disclosure');
  cli.append(element('summary','','Terminal commands (CLI)'));
  const cliBody=element('div','panel-body');
  cliBody.append(this.command('Inspect controller',['doctor']),this.command('Add a route domain',['domains','add','DOMAIN']),this.command('Store or rotate a secret',['secret','set','SECRET_NAME','--stdin'],'Read the value securely in your terminal. Never put secret values in command arguments.'));
  cli.append(cliBody);
  this.root.append(cli);
 }
 buildFusedPanel(){
  const panel=Panel('Fused Engine & account','Configure which Fused Engine this controller uses (admin only) and connect your Fused account with one click.');
  const fusedData=this.results.fused?.status==='fulfilled'?this.results.fused.value:null;
  const currentEngine=fusedData?.engineUrl||'https://eng.usefused.com';
  const connections=fusedData?.connections||{};

  // Admin-only Engine URL form.
  const cfgForm=element('form','inline-form fused-config-form');
  const engineInput=element('input','filter-input');engineInput.name='engineUrl';engineInput.value=currentEngine;engineInput.placeholder='https://eng.usefused.com';engineInput.autocomplete='off';engineInput.setAttribute('aria-label','Fused Engine URL');
  const saveBtn=Button({label:'Save Engine URL (Admin)',variant:'primary'});saveBtn.type='submit';
  const cfgFeedback=element('div','proposal-feedback');cfgFeedback.hidden=true;
  const cfgRow=element('div','inline-form-row');cfgRow.append(engineInput,saveBtn);
  cfgForm.append(element('p','muted','Only an admin (owner passkey or all-access login) can change the controller’s Fused Engine URL.'),cfgRow,cfgFeedback);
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
  const connectBtn=Button({label:'Connect Fused account',variant:'primary'});connectBtn.type='submit';
  const connectRow=element('div','inline-form-row');connectRow.append(connName,connectBtn);
  const renderPendingFused=pending=>{
   if(!pending?.authorizationUrl)return;
   connFeedback.hidden=false;
   connFeedback.replaceChildren();
   connFeedback.className='proposal-feedback is-pending';
   const link=element('a','button button-primary','Open Fused sign-in & authorize ↗');
   link.href=pending.authorizationUrl;link.target='_blank';link.rel='noopener noreferrer';
   const dismiss=Button({label:'Dismiss',onClick:()=>{this.pendingFusedAuth=null;connFeedback.hidden=true;}});
   const pendingActions=element('div','proposal-pending-actions');pendingActions.append(link,dismiss);
   connFeedback.append(element('p','',`Complete Fused sign-in in your browser for connection "${pending.name}". After authorizing, return here.`),pendingActions);
  };
  if(this.pendingFusedAuth)renderPendingFused(this.pendingFusedAuth);
  connectForm.append(element('h3','subheading','Fused account connections'),connectRow,connFeedback);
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
   panel.content.append(EmptyState('No Fused account connected','Click "Connect Fused account" above to link your Fused account to this controller.'));
  }
  return panel.node;
 }
}
