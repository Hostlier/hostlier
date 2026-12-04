import {StatusBadge,OperationList} from './components.js';
import {element,routeLink,Panel,Facts,LinkList,CommandCard,InventoryTable,JsonDetails} from './primitives.js';
import {appPath} from './navigation.js';
import {formatBytes,formatCpu,formatPercent,hashBadge,imageNode,parseByteSize,parseCpuCores,UsageBar} from './format.js';
import {renderMemoryDeployment,renderCronDeployment,renderServiceCronPanel,renderWorkflowAppDeployment,renderFunctionDeployment} from './workloads.js';
import {buildPodResourcesPanel} from './workload-forms.js';

function allocationSummary(spec){
 const parts=[];
 if(spec?.resources?.cpu)parts.push(`${spec.resources.cpu} CPU`);
 if(spec?.resources?.memory)parts.push(`${spec.resources.memory} RAM`);
 return parts.length?parts.join(' · '):'Default';
}

function requestsSummary(spec){
 const parts=[];
 if(spec?.requests?.cpu)parts.push(`${spec.requests.cpu} CPU`);
 if(spec?.requests?.memory)parts.push(`${spec.requests.memory} RAM`);
 return parts.length?parts.join(' · '):'';
}

function autoscalingSummary(spec){
 const a=spec?.autoscaling;
 if(!a)return 'Not configured';
 const range=`${a.minReplicas??1}–${a.maxReplicas??1} replicas`;
 return a.cpuTargetPercent?`${range} · target ${a.cpuTargetPercent}% CPU`:range;
}

function securityBadges(security){
 if(!security)return null;
 const chips=[];
 if(security.readOnlyRootFilesystem)chips.push('Read-only FS');
 if(security.noNewPrivileges)chips.push('No new privs');
 if(security.noSwap)chips.push('No swap');
 if(security.dropCapabilities?.length)chips.push(`Drop ${security.dropCapabilities.join(',')}`);
 if(security.pidsLimit)chips.push(`PIDs ≤ ${security.pidsLimit}`);
 if(security.runAsNonRoot)chips.push('Non-root');
 if(!chips.length)return null;
 const wrap=element('div','series-attrs');
 for(const label of chips)wrap.append(element('span','attr-chip',label));
 return wrap;
}

// Render the live KPI strip on an application's Overview tab.
export function renderAppOverviewKpis(data,observed){
 const spec=data?.spec||{};
 const sidecarEntries=Object.entries(spec.sidecars||{});
 const volumeCount=Object.keys(spec.volumes||{}).length+sidecarEntries.reduce((sum,[,s])=>sum+Object.keys(s.volumes||{}).length,0);
 const secretCount=Object.keys(data?.secretRefs||{}).length;
 const resourceCount=Object.keys(data?.resourceRefs||{}).length;
 const cronCount=Object.keys(spec.cron||{}).length;

 let cpuLimit=parseCpuCores(spec.resources?.cpu);
 let memLimit=parseByteSize(spec.resources?.memory);
 for(const [,sc] of sidecarEntries){
  const c=parseCpuCores(sc.resources?.cpu);const m=parseByteSize(sc.resources?.memory);
  if(c!=null)cpuLimit=(cpuLimit||0)+c;
  if(m!=null)memLimit=(memLimit||0)+m;
 }

 const cpuUsed=observed?.usage?.cpuCores??null;
 const memUsed=observed?.usage?.memoryBytes??null;
 const cpuRatio=cpuUsed!=null&&cpuLimit>0?cpuUsed/cpuLimit:null;
 const memRatio=memUsed!=null&&memLimit>0?memUsed/memLimit:null;

 const strip=element('div','kpi-strip');
 const addKpi=(label,value,detail,{meta='',ratio=null,tone='default'}={})=>{
  const card=element('article','kpi-card');
  const head=element('div','kpi-card-head');head.append(element('span','kpi-label',label));
  if(meta)head.append(element('span','kpi-meta',meta));
  card.append(head,element('strong','kpi-value',value));
  if(ratio!=null&&Number.isFinite(ratio))card.append(UsageBar(ratio,{tone:ratio>=0.85?'attention':tone,label:`${label} ${formatPercent(ratio)}`}));
  if(detail)card.append(element('p','kpi-detail',detail));
  strip.append(card);
 };

 const sleeping=data?.runtimeStatus?.idleSleeping||observed?.status==='sleeping';
 const readyText=observed?.available?`${observed.readyReplicas??'—'} / ${observed.desiredReplicas} ready`:'Pending observation';
 const stateLabel=sleeping?'Sleeping':!observed?.available?(data?.status||'Unknown'):observed.oomKilled?'Out of memory':observed.running?'Running':'Stopped';
 addKpi('Workload status',stateLabel,observed?.restartCount?`${readyText} · ${observed.restartCount} restart${observed.restartCount===1?'':'s'}`:spec.sleepAfter?`${readyText} · sleeps after ${spec.sleepAfter}`:readyText,{meta:observed?.oomKilled?'OOM':sleeping?'Idle':'Live',tone:observed?.oomKilled?'attention':'default'});
 addKpi('CPU usage',cpuUsed!=null?formatCpu(cpuUsed):'—',cpuLimit?`Allocated ${formatCpu(cpuLimit)}`:observed?.usage?.reason||'Live container CPU',{meta:cpuRatio!=null?formatPercent(cpuRatio):'',ratio:cpuRatio});
 addKpi('Memory usage',memUsed!=null?formatBytes(memUsed):'—',memLimit?`Allocated ${formatBytes(memLimit)}`:observed?.usage?.reason||'Live working set',{meta:memRatio!=null?formatPercent(memRatio):'',ratio:memRatio});
 addKpi('Topology',`${1+sidecarEntries.length} container${sidecarEntries.length?'s':''}`,[volumeCount?`${volumeCount} volume${volumeCount===1?'':'s'}`:null,cronCount?`${cronCount} cron${cronCount===1?'':'s'}`:null,resourceCount?`${resourceCount} resource${resourceCount===1?'':'s'}`:null,secretCount?`${secretCount} secret${secretCount===1?'':'s'}`:null].filter(Boolean).join(' · ')||'Standalone service');
 return strip;
}

// Each app has its own dashboard. Read and render only the selected section.
export function renderDeploymentDetails(page,data){
 const spec=data.spec||{};const view=page.appView||'overview';
 if(view==='logs')return;
 if(view==='overview'&&spec.kind==='memory'){renderMemoryDeployment(page,data);return;}
 if(view==='overview'&&spec.kind==='cron'){renderCronDeployment(page,data);return;}
 if(view==='overview'&&spec.kind==='workflow'){renderWorkflowAppDeployment(page,data);return;}
 if(view==='overview'&&spec.kind==='function'){renderFunctionDeployment(page,data);return;}
 if(view==='resources'){
  const resources=Panel('Connected resources','Databases and caches used by this application.');
  resources.content.append(LinkList(Object.entries(data.resourceRefs||{}).map(([name,resource])=>({label:`${name} · ${resource}`,path:'/resources/'+encodeURIComponent(resource)+'?app='+encodeURIComponent(data.name)})),'This app has no connected databases or caches.'));page.detailBody.append(resources.node);return;
 }
 if(view==='activity'){
  const activity=Panel('Recent activity','Changes to this application.');const list=element('div','operation-list');page.activityError=element('p','notice');page.activityError.hidden=true;activity.content.append(page.activityError,list);page.appOperations=OperationList(list);page.detailBody.append(activity.node);
  const workflow=Panel('Deployment steps');page.workflowBody=workflow.content;page.workflowBody.append(element('p','muted','Loading workflow steps…'));page.detailBody.append(workflow.node);return;
 }
 if(view==='overview'){
  const controls=element('div','detail-actions');const badge=StatusBadge();
  const sleeping=data.runtimeStatus?.idleSleeping;
  badge.update(sleeping?'sleeping':data.status,data.status==='running'&&!sleeping?'active':'default');
  const quickLinks=element('div','detail-quick-links');
  quickLinks.append(routeLink('View metrics →',appPath(data.name,'metrics')),routeLink('View logs →',appPath(data.name,'logs')),routeLink('Edit pod resources →',appPath(data.name,'settings')));
  controls.append(badge.node);
  if(data.swarmId&&data.swarmId!=='default'){
   const sLabel=page.swarmLabel?page.swarmLabel(data.swarmId):data.swarmId;
   controls.append(routeLink('Swarm · '+sLabel,'/swarms/'+encodeURIComponent(sLabel),'workload-type text-link'));
  }
  controls.append(quickLinks);page.detailBody.append(controls);

  page.appOverviewKpis=element('div');page.detailBody.append(page.appOverviewKpis);

  const grid=element('div','detail-grid');
  const health=Panel('How it’s running');page.observedFacts=health.content;grid.append(health.node);
  const sidecars=Object.entries(spec.sidecars||{});
  const reqStr=requestsSummary(spec);
  const summary=Panel('Current deployment');
  summary.content.append(Facts([
   ['Address',data.url||'Private application'],
   ['Image',imageNode(spec.image)],
   ['Revision',hashBadge(data.revision)],
   ['Allocation',reqStr?`${allocationSummary(spec)} (req ${reqStr})`:allocationSummary(spec)],
   ['Components',`${1+sidecars.length}${sidecars.length?` (app, ${sidecars.map(([n])=>n).join(', ')})`:' (app)'}`],
   ...(spec.autoscaling?[['Autoscaling',autoscalingSummary(spec)]]:[]),
   ...(spec.sleepAfter?[['Idle sleep',`After ${spec.sleepAfter}`]]:[]),
   ['Health check',spec.health?.path||spec.health?.exec?.join(' ')||'Not configured'],
  ]));
  grid.append(summary.node);page.detailBody.append(grid);

  const observedComponents=data.runtimeStatus?.components||[];
  const componentRows=[{name:'app',spec},...sidecars.map(([name,sc])=>({name,spec:sc}))].map(row=>({...row,observation:observedComponents.find(v=>v.name===row.name)}));
  const compPanel=Panel('Containers & storage','Active workload containers, allocations and mounted volumes.');
  compPanel.content.append(InventoryTable([
   ['Component',row=>row.name],
   ['Image',row=>imageNode(row.spec.image,{compact:true})],
   ['Allocation',row=>allocationSummary(row.spec)],
   ['Volumes',row=>Object.entries(row.spec.volumes||{}).map(([n,v])=>`${n} (${v.size||v.mount})`).join(', ')||'None'],
   ['Process',row=>row.observation?(row.observation.running?'Running':'Stopped'):'Active'],
  ],componentRows));
  page.detailBody.append(compPanel.node);

  const cronPanel=renderServiceCronPanel(data,page.api);
  if(cronPanel)page.detailBody.append(cronPanel);
  return;
 }
 const podResPanel=buildPodResourcesPanel(page.proposalContext(),data);
 if(podResPanel)page.detailBody.append(podResPanel);
 const endpoints=Panel('Endpoints','Named listeners, public addresses and upstream transports.');
 const listeners=Object.entries(spec.endpoints||{}).map(([name,value])=>({name,...value}));
 if(!listeners.length&&spec.endpoint)listeners.push({name:'primary',...spec.endpoint});
 endpoints.content.append(InventoryTable([['Endpoint',row=>row.name+(row.name===spec.primaryEndpoint?' · primary':'')],['Exposure',row=>row.exposure],['Address',row=>row.route||'Internal'],['Port',row=>row.port||'None'],['Upstream',row=>row.protocol||'http'],['HTTP versions',row=>(row.httpVersions||['h1','h2']).join(', ')]],listeners,{emptyTitle:'No inbound endpoints'}));page.detailBody.append(endpoints.node);
 const permissions=trafficPolicyRows(listeners);
 if(permissions.length){const policies=Panel('Traffic policies','Only these paths and methods are admitted on policy endpoints. Other requests in their reserved paths are denied.');policies.content.append(InventoryTable([['Endpoint',row=>row.endpoint],['Protocol',row=>row.protocol],['Path',row=>row.path],['Methods',row=>row.methods],['Client HTTP',row=>row.versions],['Idle timeout',row=>row.timeout]],permissions));page.detailBody.append(policies.node);}
 const components=Panel('Components','Primary workload and declared sidecars.');const observed=data.runtimeStatus?.components||[];
 const rows=[{name:'app',spec},...Object.entries(spec.sidecars||{}).map(([name,spec])=>({name,spec}))].map(row=>({...row,observation:observed.find(value=>value.name===row.name)}));
 components.content.append(InventoryTable([['Component',row=>row.name],['Image',row=>imageNode(row.spec.image)],['Allocation',row=>allocationSummary(row.spec)],['Process',row=>row.observation?(row.observation.running?'Running':'Stopped'):'Not observed'],['Ready',row=>row.observation?String(row.observation.ready):'Unknown'],['Restarts',row=>row.observation?.restartCount??'—']],rows));page.detailBody.append(components.node);
 const configuration=Panel('Configuration','Health checks, storage, environment variable names, security posture and secret references.');
 const secNode=securityBadges(spec.security);
 configuration.content.append(Facts([
  ['Health check',spec.health?.path||spec.health?.exec?.join(' ')||'Not configured'],
  ['Timeout',spec.health?.timeoutSeconds?`${spec.health.timeoutSeconds}s`:'Default'],
  ['Environment names',Object.keys(spec.env||{}).join(', ')||'None'],
  ['Secret references',Object.keys(data.secretRefs||{}).join(', ')||'None'],
  ['Autoscaling',autoscalingSummary(spec)],
  ...(spec.sleepAfter?[['Idle sleep',`After ${spec.sleepAfter}`]]:[]),
  ...(requestsSummary(spec)?[['Resource requests',requestsSummary(spec)]]:[]),
  ...(data.swarmId?[['Swarm',routeLink(page.swarmLabel?page.swarmLabel(data.swarmId):data.swarmId,'/swarms/'+encodeURIComponent(page.swarmLabel?page.swarmLabel(data.swarmId):data.swarmId))]]:[]),
  ...(secNode?[['Container security',secNode]]:[]),
 ]));
 configuration.content.append(InventoryTable([['Volume',row=>row.name],['Mount',row=>row.mount],['Size',row=>row.size]],Object.entries(spec.volumes||{}).map(([name,value])=>({name,...value})),{emptyTitle:'No persistent volumes'}));
 const files=Object.entries(spec.configs||{}).map(([name,value])=>({name,...value}));
 configuration.content.append(InventoryTable([['Managed file',row=>row.name],['Mount',row=>row.mount],['Source',row=>row.secret?'Encrypted secret reference':'Reviewed configuration'],['Access',()=> 'Read-only']],files,{emptyTitle:'No managed configuration files'}));
 configuration.content.append(JsonDetails('Advanced project configuration',spec));page.detailBody.append(configuration.node);
 const revisions=Panel('Revision history','Retained revisions available for rollback inspection.');revisions.content.append(InventoryTable([['Revision',row=>hashBadge(row.id)],['Image',row=>imageNode(row.spec?.image)]],data.revisions||[],{emptyTitle:'No older revisions'}));page.detailBody.append(revisions.node);
 const command=args=>page.command(args);const handoffs=Panel('Continue in the CLI','These commands target the selected controller. Review plans and hardware approvals in your terminal.');
 for(const [title,args]of [['Inspect application',['status',data.name]],['Update from your project',['update','--file','PROJECT_FILE']],['Change allocation',['scale',data.name,'--cpu','CPU_CORES','--memory','MEMORY_SIZE']],['Rollback to a revision',['rollback',data.name,'--revision','REVISION_ID']],['Manage components',['sidecar','attach',data.name,'--name','COMPONENT','--file','MEMBER_FILE']],['Restart application',['restart',data.name]]])handoffs.content.append(CommandCard(title,args,command));
 const advanced=element('details','json-details');advanced.append(element('summary','','Manage from the CLI'),handoffs.node);page.detailBody.append(advanced);
}

// Traffic permissions show the same method, service and endpoint inheritance applied by the edge.
export function trafficPolicyRows(listeners){
 const rows=[];
 for(const endpoint of listeners){
  for(const [service,policy]of Object.entries(endpoint.grpc?.services||{}))for(const [method,override]of Object.entries(policy.methods||{}))rows.push({endpoint:endpoint.name,protocol:'gRPC',path:`/${service}/${method}`,methods:'POST',versions:'h2',timeout:idleBudget(override.idleTimeoutSeconds||policy.idleTimeoutSeconds||endpoint.idleTimeoutSeconds)});
  for(const policy of Object.values(endpoint.http?.routes||{}))rows.push({endpoint:endpoint.name,protocol:policy.protocol,path:policy.path,methods:(policy.methods||[]).join(', '),versions:policy.httpVersions?.join(', ')||(policy.protocol==='websocket'?'h1':'Any enabled'),timeout:idleBudget(policy.idleTimeoutSeconds||endpoint.idleTimeoutSeconds)});
 }
 return rows;
}

// A zero budget inherits the proxy's default instead of claiming an unlimited stream lifetime.
function idleBudget(seconds){return seconds?`${seconds}s`:'Proxy default';}
