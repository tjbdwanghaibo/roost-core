import {pathToFileURL} from 'node:url';
const {Player} = await import(pathToFileURL(process.cwd() + '/examples/genrecheck/reportplayer/player.mjs'));
import {readFileSync} from 'node:fs';
for (const raw of readFileSync(0,'utf8').trim().split('\n')) {
  const [cp,page] = JSON.parse(raw);
  const p = new Player();
  const g = p.select(cp.ID);
  console.log('source',raw);
  console.log('installed',p.install(g,cp),'units',p.units.size);
  console.log('accepted',p.accept(g,page),'played',p.next(),'board',Array.from(p.units.values(),u=>[u.ID,u.HP]),'result',p.result);
}
