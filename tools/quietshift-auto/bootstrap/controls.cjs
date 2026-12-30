'use strict';
// A small, optional endpoint for the *active* window. Reuse the existing
// request/reply transport in Tk, Tauri and Electron, without creating jobs
// in the user's task database or widening any task permissions.
function controls(board,tasks) {
  return {tasks,checks(original) {
    const slots=new Map();
    function attach(child,version) {
      original?.attach(child,version);
      const slot={output:child.stdin,busy:false};
      slots.set(version,slot);
      child.once('close',()=>{if(slots.get(version)===slot)slots.delete(version);});
    }
    function receive(data,version) {
      const slot=slots.get(version);
      const ticket=data?.ticket;
      if(!slot?.output?.writable || !Number.isSafeInteger(ticket))return;
      const reply={method:'task.reply',ticket};
      const send=()=>{
        if(slots.get(version)===slot && slot.output.writable && slot.output.writableLength<1048576)
          slot.output.write(JSON.stringify(reply)+'\n');
      };
      const reject=message=>{reply.error=message;send();};
      if(data.op!=='submit'||data.request?.type!=='quietshift.checks') {
        if(original)return original.receive(data,version);
        return reject('Task access denied');
      }
      const args=data.request.input;
      const ok=value=>{reply.value=value;send();};
      if(args?.action==='status') return ok(board.checks.status());
      if(slot.busy) return reject('正在保存检查设置。');
      if(args?.action==='check') {
        board.manual();
        return ok(board.checks.status());
      }
      if(args?.action!=='set') return reject('检查设置操作无效。');
      slot.busy=true;
      board.checks.set(args.interval).then(ok,()=>reject('检查设置没有保存，请核对时间和目录权限。'))
        .finally(()=>{slot.busy=false;});
    }
    return {attach,receive};
  }};
}
module.exports={controls};
