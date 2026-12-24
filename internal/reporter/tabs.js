const tabs=[...document.querySelectorAll('[role=tab]')];
const show=t=>tabs.forEach(o=>{const on=o===t;o.setAttribute('aria-selected',on);
  document.getElementById(o.getAttribute('aria-controls')).hidden=!on});
tabs.forEach(t=>t.onclick=()=>show(t));
const linked=tabs.find(t=>'#'+t.id.replace('tab-','')===location.hash);if(linked)show(linked);
document.querySelectorAll('.failpart').forEach(a=>a.onclick=e=>{e.preventDefault();show(tabs[0]);
  const row=document.getElementById('step-'+a.dataset.step);if(!row)return;
  row.scrollIntoView({block:'center'});row.classList.add('flash');setTimeout(()=>row.classList.remove('flash'),2500)});
const logData=document.getElementById('log-data');
if(logData){
  const lines=logData.value.split('\n'),view=document.getElementById('log-view'),count=document.getElementById('log-count'),
    box=document.getElementById('log-search'),panel=document.getElementById('panel-logs'),MAX=5000;
  const esc=t=>t.replace(/&/g,'&amp;').replace(/</g,'&lt;');
  const mark=(line,q)=>{let out='',low=line.toLowerCase(),i=0,j;
    while((j=low.indexOf(q,i))>=0){out+=esc(line.slice(i,j))+'<mark>'+esc(line.slice(j,j+q.length))+'</mark>';i=j+q.length}
    return out+esc(line.slice(i))};
  let shown=lines;
  const render=()=>{const q=box.value.trim().toLowerCase();
    shown=q?lines.filter(l=>l.toLowerCase().includes(q)):lines;
    view.innerHTML=shown.slice(0,MAX).map(l=>q?mark(l,q):esc(l)).join('\n');
    count.textContent=(q?shown.length+' of '+lines.length+' lines match':lines.length+' lines')+(shown.length>MAX?' (first '+MAX+' shown; the download has them all)':'')};
  let timer;box.oninput=()=>{clearTimeout(timer);timer=setTimeout(render,150)};
  render();
  document.getElementById('log-download').onclick=()=>{const q=box.value.trim(),d=panel.dataset,fence='````';
    const md='# Device logs: '+d.title+'\n\n- Test: `'+d.key+'`\n- Result: '+d.verdict+'\n- Run started: '+d.started+
      '\n- Lines: '+shown.length+(q?' of '+lines.length+' (search: "'+q+'")':'')+'\n\n'+fence+'text\n'+shown.join('\n')+'\n'+fence+'\n';
    const a=document.createElement('a');a.href=URL.createObjectURL(new Blob([md],{type:'text/markdown'}));
    a.download=d.key+'-device-logs.md';document.body.appendChild(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(a.href),1000)};
}
