'use strict';
const path=require('node:path');
const {data,json,must,serial}=require('./common.cjs');
const groups=require('./components/manifest.cjs');

// Declarations and captured probes are explicit inputs. Neither can turn an
// unverified OS operation into a passed check. No application code is run.
function adapter(root,config,values,report,add){
  const read=name=>json(path.resolve(root,name));
  const args=values;
  let set;
  const native=report.native={osVerified:false,adapter:'unknown',probe:'missing'};
  const fail=(code,source='static')=>add(code,'Error',source);
  const manifest=args.manifest??(report.installed?.layout==='components'?
    path.join(args.installed,'component-base.qsu'):undefined);
  if(manifest){
    try {
      const raw=data(path.resolve(root,manifest),16<<20);
      set=args.latest?groups.verifyPair(raw,data(path.resolve(root,args.latest),16<<20),config):groups.decode(raw,config);
      native.tag=set.tag;
      add('SIGNED_MANIFEST','Passed','static');
      if(args.latest)add('SIGNED_PAIR','Passed','static');
    }catch{fail('SIGNED_MANIFEST');return;}
  }else if(args.latest||args.probe){fail('MANIFEST_REQUIRED');return;}
  const project=report.project.components;
  const needs=set?!!set.system:project?.machine;
  if(!needs&&!args.adapter&&!args.probe&&!project&&!args.manifest){delete report.native;return;}
  if(report.installed?.gatePinned)add('GATE_PIN','Passed','static');
  if(args.adapter){
    try {
      const declaration=read(args.adapter);
      const keys=['acl','authorization','receipts','health','rollback','services'];
      must(declaration.format==='quietshift/adapter/1'&&['custom','fixed-gate'].includes(declaration.kind)&&
        Object.keys(declaration).every(k=>['format','kind',...keys].includes(k))&&
        keys.every(k=>declaration[k]===undefined||typeof declaration[k]==='boolean'),'adapter');
      native.adapter=declaration.kind;
      add('ADAPTER_DECLARED','Info','declaration');
      const services=set?set.components.some(c=>c.role==='service'):project?.services;
      for(const key of keys)if((key!=='services'||services)&&declaration[key]!==true)
        add('NO_DECLARED_'+key.toUpperCase(),'Warning','declaration');
      if(native.adapter==='fixed-gate'&&report.installed&&!report.installed.gatePinned)fail('MISSING_GATE');
    }catch{fail('ADAPTER_INPUT','declaration');}
  }else if(needs)add('ADAPTER_UNVERIFIED','Warning','static');
  if(needs)add('OS_VALIDATION_REQUIRED','Info','system');
  if(!args.probe){
    if(needs)add('NO_LIVE_RECEIPTS','Info','runtime-probe');
    return;
  }
  const source='runtime-probe';
  native.probe='invalid';
  try{
    const probe=read(args.probe);
    if(probe.format!=='quietshift/native-probe/1'||probe.id!==config.id||
       probe.target!==config.target||probe.digest!==set.hash){fail('PROBE_BINDING',source);return;}
    must(Array.isArray(probe.observed)&&probe.observed.length<=64,'receipts');
    const current=new Map(),all=new Map(set.components.map(c=>[c.id,c]));
    const files=new Map(set.image.entries);
    const errors=new Set();
    for(const item of probe.observed){
      const c=all.get(item?.id);
      must(c&&!current.has(item.id)&&typeof item.healthy==='boolean'&&
        typeof item.version==='string'&&/^v/.test(item.version)&&typeof item.sha256==='string','receipt');
      const n=serial(item.version);
      current.set(item.id,n);
      if(!item.healthy)errors.add('COMPONENT_UNHEALTHY');
      if(item.role!==c.role)errors.add('COMPONENT_ROLE');
      if(item.version!==c.version)errors.add(c.scope==='machine'?'PROTECTED_VERSION':
        ['launcher','bootstrap','supervisor'].includes(c.role)?'LAUNCHER_VERSION':'APP_VERSION');
      if(item.sha256!==files.get(c.files[0]).sha256)errors.add('COMPONENT_DIGEST');
    }
    for(const c of all.values()){
      if(c.scope==='machine'||['app','launcher','bootstrap','supervisor'].includes(c.role)){
        if(!current.has(c.id))errors.add('MISSING_RECEIPT');
      }
      for(const [id,min] of Object.entries(c.requires))if(current.has(id)&&current.get(id)<serial(min))
        errors.add('LIVE_DEPENDENCY');
    }
    for(const code of errors)fail(code,source);
    native.probe=errors.size?'mismatch':'matched';
    if(!errors.size)add('OBSERVATIONS_MATCH','Passed',source);
  }catch{fail('PROBE_INPUT',source);}
}
module.exports={adapter};
