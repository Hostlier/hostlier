// Operator management of invite-only apps: invites, per-invitee token permission and access tokens.
// Every change is a passkey-approved proposal; token secrets appear only in the executed result, once.
import {Button,EmptyState} from './components.js';
import {element,Panel,InventoryTable,humanTime} from './primitives.js';
import {formField,textInput,selectControl,checkboxControl,submitProposal} from './proposals.js';

export const tokenTTLOptions=[['30d','30 days'],['7d','7 days'],['90d','90 days'],['365d','1 year'],['never','Never expires']];
const remembered={app:''};
const appPath=app=>'/api/app-access/'+encodeURIComponent(app);

export function tokenExpiry(ms){return ms?humanTime(ms):'Never';}

// buildAppAccessPanel renders the invite-only app picker and the selected app's invites and tokens.
export function buildAppAccessPanel(ctx,{apps=[]}={}){
 const panel=Panel('App access','Who may open invite-only apps, who may create access tokens, and the tokens that exist.');
 const list=Array.isArray(apps)?apps:[];
 if(!list.length){panel.content.append(EmptyState('No invite-only apps','Deploy an app with access.mode: invite to manage its visitors here.'));return panel.node;}
 if(!list.includes(remembered.app))remembered.app=list[0];
 const picker=selectControl('app',list.map(app=>[app,app]),remembered.app);
 const body=element('div','app-access-body');
 // Secrets live outside the reloaded body so a refresh after creation cannot hide them before they are copied.
 const secrets=element('div','app-access-secrets');
 picker.addEventListener('change',()=>{remembered.app=picker.value;load();});
 panel.content.append(formField('Application',picker),secrets,body);
 const load=async()=>{
  const app=remembered.app;body.replaceChildren(element('p','muted','Loading…'));
  try{
   const [invites,tokens]=await Promise.all([ctx.api(appPath(app)+'/invites'),ctx.api(appPath(app)+'/tokens')]);
   if(!ctx.current()||app!==remembered.app)return;
   body.replaceChildren(...renderAppAccess(ctx,app,invites?.invites||[],tokens?.tokens||[],load,secrets));
  }catch(error){body.replaceChildren(EmptyState('Unavailable',error.message||'Could not read app access.'));}
 };
 load();
 return panel.node;
}

// renderAppAccess is separate from loading so it can be tested with fixed data.
export function renderAppAccess(ctx,app,invites,tokens,reload=()=>{},secrets=element('div','app-access-secrets')){
 const feedback=element('div','proposal-feedback');feedback.hidden=true;
 const propose=(endpoint,payload,button,successMessage,onSuccess)=>submitProposal({...ctx,onComplete:()=>{ctx.onComplete?.();reload();}},{endpoint,payload,feedback,submitButton:button,successMessage,onSuccess});
 const inviteTable=InventoryTable([
  ['Email',row=>row.email],
  ['Invited',row=>humanTime(row.createdAt)],
  ['Tokens',row=>{
   const toggle=Button({label:row.tokens?'Withdraw token permission':'Allow tokens',onClick:()=>propose(appPath(app)+'/invites/'+encodeURIComponent(row.email)+'/tokens',{allowed:!row.tokens},toggle,row.tokens?`Withdrew token permission for ${row.email}; their tokens were revoked.`:`${row.email} may now create tokens.`)});
   const wrap=element('span','');wrap.append(element('span','muted',row.tokens?'Allowed ':'Not allowed '),toggle);return wrap;
  }],
  ['Action',row=>{const btn=Button({label:'Revoke',onClick:()=>propose(appPath(app)+'/invites/'+encodeURIComponent(row.email)+'/revoke',{},btn,`Revoked ${row.email} and their tokens.`)});return btn;}],
 ],invites,{emptyTitle:'No invites',emptyDescription:'Invite someone below.'});

 const inviteForm=element('form','proposal-form');
 const email=textInput('email',{placeholder:'ada@example.com',required:true,type:'email'});
 const link=checkboxControl('link','Also create a single-use sign-in link');
 const allow=checkboxControl('tokens','Allow this person to create access tokens');
 const inviteButton=Button({label:'Invite',variant:'primary'});inviteButton.type='submit';
 inviteForm.append(formField('Email',email),link.wrap,allow.wrap,inviteButton);
 inviteForm.addEventListener('submit',event=>{event.preventDefault();propose(appPath(app)+'/invites',{email:email.value.trim(),link:link.input.checked,tokens:allow.input.checked},inviteButton,`Invited ${email.value.trim()}.`,result=>{if(result?.link)secrets.replaceChildren(secretBlock('Sign-in link (shown once)',result.link));});});

 const tokenTable=InventoryTable([
  ['Name',row=>row.name||'—'],
  ['Email',row=>row.email],
  ['Expires',row=>tokenExpiry(row.expiresAt)],
  ['Last used',row=>row.lastUsedAt?humanTime(row.lastUsedAt):'Never'],
  ['Created by',row=>String(row.createdBy||'').startsWith('self:')?'Invitee':'Operator'],
  ['Action',row=>{const btn=Button({label:'Revoke',onClick:()=>propose(appPath(app)+'/tokens/'+encodeURIComponent(row.id)+'/revoke',{},btn,'Token revoked.')});return btn;}],
 ],tokens,{emptyTitle:'No access tokens',emptyDescription:'Create one below for scripts, gRPC clients or functions.'});

 const tokenForm=element('form','proposal-form');
 const owner=selectControl('email',invites.map(row=>[row.email,row.email]),invites[0]?.email||'');
 const name=textInput('name',{placeholder:'ci'});name.maxLength=64;
 const ttl=selectControl('ttl',tokenTTLOptions,'30d');
 const tokenButton=Button({label:'Create token',variant:'primary'});tokenButton.type='submit';tokenButton.disabled=!invites.length;
 tokenForm.append(formField('Invitee',owner,'Operators can issue tokens for any invitee.'),formField('Name',name),formField('Expires',ttl),tokenButton);
 tokenForm.addEventListener('submit',event=>{event.preventDefault();propose(appPath(app)+'/tokens',{email:owner.value,name:name.value.trim(),ttl:ttl.value},tokenButton,'Token created.',result=>{if(result?.token)secrets.replaceChildren(secretBlock('Access token (copy it now; it will not be shown again)',result.token));});});

 return [feedback,element('h3','','Invites'),inviteTable,inviteForm,element('h3','','Access tokens'),tokenTable,tokenForm];
}

function secretBlock(label,value){
 const wrap=element('div','secret-once');const dismiss=element('button','button','Done');dismiss.type='button';dismiss.addEventListener('click',()=>wrap.remove());
 const code=element('code','cli-command',value);
 const copy=element('button','button','Copy');copy.type='button';
 copy.addEventListener('click',async()=>{try{await navigator.clipboard.writeText(value);copy.textContent='Copied';}catch{copy.textContent='Select and copy';}});
 wrap.append(element('p','muted',label),code,copy,dismiss);return wrap;
}
