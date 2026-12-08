#!/usr/bin/env ruby
# Opt-in real-process drill. No external database URLs, ports, docker context or existing project accepted.
require 'json'
require 'yaml'
require 'net/http'
require 'socket'
require 'open3'
require 'tmpdir'
require 'timeout'
require 'base64'
require 'fileutils'
require 'securerandom'
$stdout.sync = true
ROOT = File.expand_path('../..', __dir__)
GAME = 'sidcheck'
WORK = Dir.mktmpdir('sid-state-')
GEN = File.join(WORK, GAME)
@pids = {}
@ports = {}
@env = ENV.to_h.select { |k,_| %w[PATH HOME USER LOGNAME LANG LC_ALL TMPDIR GOCACHE GOMODCACHE GOPATH GOROOT].include?(k) }.merge('GOPROXY'=>'off','GOWORK'=>'off','GOFLAGS'=>'-mod=mod','ROOST_RELAY_TOKEN_KEY'=>SecureRandom.hex(32),'MONGOSH_DISABLE_TELEMETRY'=>'1','DO_NOT_TRACK'=>'1')

def check(ok, message)
  raise message unless ok
end
def cmd(*args, dir: GEN, json: false, stdin: '')
  out, err, status = Open3.capture3(@env,*args,chdir:dir,unsetenv_others:true,stdin_data:stdin)
  raise "#{File.basename(args[0])} #{args[1]} failed: #{err.lines.last(18).join} #{out.lines.last(5).join}" unless status.success?
  json ? JSON.parse(out) : out
end
def port(name)
  @ports[name] ||= loop do
    n = TCPServer.open('127.0.0.1',0) { |s| s.addr[1] }
    break n unless @ports.value?(n)
  end
end
def addr(name); "127.0.0.1:#{port(name)}" end
def url(name); "http://#{addr(name)}" end
def path(name); File.join(WORK,name.to_s) end
def clock; Process.clock_gettime(Process::CLOCK_MONOTONIC) end
def eventually(label, limit=20)
  until_at = clock + limit
  loop do
    return if yield
    raise "timeout: #{label}" if clock >= until_at
    sleep 0.1
  end
end
def launch(name,*args,input: File::NULL)
  check(!@pids[name], "duplicate process #{name}")
  @pids[name]=Process.spawn(@env,*args,chdir:GEN, in:input, out:path("#{name}.log"),err:[:child,:out], unsetenv_others:true)
end
def running(name)
  pid=@pids.fetch(name)
  if Process.waitpid(pid, Process::WNOHANG)
    @pids.delete(name)
    raise "#{name} exited (#{$?}): #{File.readlines(path("#{name}.log")).last(15).join}"
  end
  true
end
def stop(name, sig='TERM', limit=18)
  pid=@pids[name]; return unless pid
  begin
    return if Process.waitpid(pid,Process::WNOHANG)
    Process.kill(sig,pid)
    until_at=clock+limit
    until Process.waitpid(pid, Process::WNOHANG)
      if clock >= until_at
        Process.kill('KILL',pid); Process.waitpid(pid)
        raise "#{name}: graceful stop timed out" unless @cleaning
        break
      end
      sleep 0.05
    end
  rescue Errno::ESRCH
    Process.waitpid(pid) rescue nil
  rescue Errno::ECHILD
  ensure
    @pids.delete(name)
  end
end
def get(name,route,body:nil,token:nil)
  http=Net::HTTP.new('127.0.0.1',port(name),nil);http.open_timeout=1;http.read_timeout=5
  r=body.nil? ? Net::HTTP::Get.new(route) : Net::HTTP::Post.new(route)
  if body; r['Content-Type']='application/json'; r.body=JSON.generate(body); end
  r['Authorization']="Bearer #{token}" if token
  http.request(r)
end
def post(name,method,body,ok:true)
  r=get(name,"/portal/#{method}",body:body); v=JSON.parse(r.body)
  check(v['ok']==ok,"#{name} /portal/#{method}: HTTP #{r.code}, ok=#{v['ok']} code=#{v['code']} message=#{v['message']}")
  v
end
def ready(name,route='/readyz',via:name)
  eventually("#{name} #{route}",60) do
    running(name)
    begin; get(via,route).code=='200'; rescue Errno::ECONNREFUSED, EOFError, Net::ReadTimeout, Errno::ECONNRESET; false; end
  end
end
def configs(service,instance)
  # macOS Ruby's built-in libyaml rejects unquoted host:port inside a flow sequence and
  # treats 00:00 as a base-60 number. Preserve the generator's actual scalar types.
  raw=File.read(File.join(GEN,"configs/service/config.#{service}.yaml"))
  raw=raw.gsub(/(endpoints: )\[([^,\]\s]+:\d+)\]/) { $1+'["'+$2+'"]' }
  raw=raw.gsub(/(business_day_start: )(\d\d:\d\d)$/) { $1+'"'+$2+'"' }
  v=YAML.safe_load(raw)
  v['ops']['addr']=addr("ops-#{instance}");v['log']['file']=false
  v['redis']['addr']=addr(:redis);v['nats']['url']="nats://#{addr(:nats)}"
  if v.key?('etcd') || %w[account game lobby].include?(service)
    v.fetch('etcd')['endpoints']=[addr(:etcd)];v['etcd']['advertise_addr']=addr("advertise-#{instance}")
  end
  v
end
def configure(instance,v)
  File.write(path("#{instance}.yaml"),YAML.dump(v))
end
def app(name,type,sid)
  launch(name,path('app'),type,'--sid',sid.to_s,'--config',path("#{name}.yaml"))
  ready(name,via:"ops-#{name}")
end
def ctl(*args);cmd(path('accountctl'),'-config',path('periodic.yaml'),*args,json:true);end
def enter(which,ticket,sid,transport='tcp')
  post(which,'enter',{'account_ticket'=>ticket,'server_id'=>sid,'transport'=>transport})
end
def servers(which,ticket,service='game',transport='tcp')
  v=post(which,'servers',{'account_ticket'=>ticket,'service'=>service,'transport'=>transport})
  check(v['population_mode']==which.to_s,"wrong response policy: #{v['population_mode']}")
  v
end
def row(v,sid); v.fetch('servers').find { |r| r['server_id']==sid } || raise("missing sid #{sid}");end
def metric(v, sid, key, n)
  r=row(v,sid); check(r.fetch(key+'_known')==!n.nil? && (n.nil? || r.fetch(key)==n),"sid #{sid} #{key}: expected #{n.inspect}, got known=#{r[key+'_known'].inspect} n=#{r[key].inspect}")
end
def login(who)
  post(:live,'login',{'channel'=>'dev','open_id'=>who,'credential'=>'dev-local','game'=>GAME})
end
def lease(suffix)
  root='/roost/account/v1/'+Base64.urlsafe_encode64("roost:#{GAME}:account",padding:false)+'/'
  r=cmd('etcdctl','--endpoints',url(:etcd),'get',root+suffix,'-w','json',json:true)
  kv=r.fetch('kvs',[]).first; kv && Integer(kv.fetch('lease',0))
end
def connect(name,ticket)
  r,w=IO.pipe
  launch(name,path('player'),addr(:game0),input:r);r.close
  w.puts(ticket);w.flush
  eventually("TCP auth ACK",8) { running(name); File.read(path("#{name}.log")).include?('authenticated') }
  w
end

%w[INT TERM HUP].each { |s| Signal.trap(s) { raise Interrupt,s } }
begin
  puts 'Building fresh game-demo + lobby; private scratch: '+WORK
  # No process or dependency is started unless the generated production composition compiles.
  cmd('go','build','-o',path('roost'),'./codegen/cmd/roost',dir:ROOT)
  cmd(path('roost'),'project','new',GAME,'-module','example.com/'+GAME,'-template','game-demo','-out',GEN,'--skip-deps',dir:ROOT)
  cmd('go','mod','edit','-replace','github.com/tjbdwanghaibo/roost-core='+ROOT)
  cmd(path('roost'),'add','lobby')
  cmd('go','build','-o',path('app'),'.');cmd('go','build','-o',path('accountctl'),'./cmd/accountctl')
  cmd('go','build','-o',path('player'),File.join(__dir__,'player.go'),dir:ROOT)
  puts 'PASS generated production application and accountctl build'
  launch(:etcd,'etcd','--name','node','--data-dir',path('etcd-data'),'--listen-client-urls',url(:etcd),'--advertise-client-urls',url(:etcd),'--listen-peer-urls',url(:peer),'--initial-advertise-peer-urls',url(:peer),'--initial-cluster','node='+url(:peer))
  ready(:etcd,'/health')
  launch(:redis,'redis-server','--bind','127.0.0.1','--port',port(:redis).to_s,'--dir',WORK,'--save','','--appendonly','no')
  launch(:nats,'nats-server','-a','127.0.0.1','-p',port(:nats).to_s,'-js','-sd',path('jetstream'))
  [:redis,:nats].each do |name|
    eventually(name) do
      running(name);begin; TCPSocket.open('127.0.0.1',port(name)) { true }; rescue Errno::ECONNREFUSED; false; end
    end
  end
  Dir.mkdir(path('mongo-data')); launch(:mongo,'mongod','--bind_ip','127.0.0.1','--port',port(:mongo).to_s,'--dbpath',path('mongo-data'),'--replSet','rs0','--oplogSize','64','--wiredTigerCacheSizeGB','0.5')
  eventually(:mongo) do
    running(:mongo); begin; TCPSocket.open('127.0.0.1',port(:mongo)) { true }; rescue Errno::ECONNREFUSED; false; end
  end
  cmd('mongosh','--norc','--quiet','mongodb://'+addr(:mongo)+'/admin?directConnection=true','--eval',"const r=rs.initiate({_id:'rs0',members:[{_id:0,host:'#{addr(:mongo)}'}]}); if(r.ok!==1) throw Error(JSON.stringify(r)); const until=Date.now()+15000; while(!db.hello().isWritablePrimary){if(Date.now()>until)throw Error('primary timeout');sleep(100)}")
  [:periodic,:live].each do |name|
    v=configs('account',name);v.fetch('web')['addr']=addr(name)
    v['account']['services']['other']={'kind'=>'game'};v['account']['population_refresh_interval']='1h'
    v['account']['session_secret']='sid-integration-local-only';v['login']['dev_token']='dev-local'
    v['portal']={'population_mode'=>name.to_s,'recommendation'=>(name==:live ? 'least_online' : 'fewest_registered_roles'),'crowded_online_threshold'=>1,'services'=>{'lobby'=>url(:lobby)},'servers'=>{'1000'=>addr(:static0),'999'=>addr(:static1),'2000'=>addr(:static_other)},'websocket_servers'=>{'1000'=>'ws://'+addr(:ws0)+'/static','999'=>'ws://'+addr(:ws1)+'/static'}}
    configure(name,v)
  end
  v=configs('lobby',:lobby);v.fetch('lobby')['listen']=addr(:lobby);configure(:lobby,v)
  groups=path('activity-groups.yaml');File.write(groups,YAML.dump({'groups'=>[{'id'=>GAME,'game_sids'=>[999,1000]}]}))
  %w[global activity match].each do |service|
    v=configs(service,service);v['activity']['groups_file']=groups if service=='activity';configure(service,v);app(service,service,1000)
  end
  [:game0,:game1].each_with_index do |name,i|
    v=configs('game',name);v.fetch('activity')['groups_file']=groups;v['mongo']['uri']='mongodb://'+addr(:mongo)+'/?replicaSet=rs0';v['dataengine']['effects']['max_bytes']=67108864
    v['player_access']['tcp'].merge!('enabled'=>true,'addr'=>addr(name));v['login']={'presence'=>{'addr'=>addr(name),'ws_addr'=>'ws://'+addr("dynamicws#{i}")+'/play','interval'=>(i==0 ? '45s' : '2s'),'tags'=>['ephemeral']}}
    configure(name,v)
  end
  # Fresh private store: first count must come via production initialization, never injected Redis keys.
  [999,1000,1002,2000].each { |id| ctl('upsert-server','-sid',id.to_s,'-service',id==2000 ? 'other' : 'game','-name',"card-#{id}",'-tags',"ops-#{id}") }
  ctl('merge-server','-from','1002','-into','1000','-note','isolated test')
  [0,999,1000,1002,2000].each { |id| check(lease("servers/#{id}")==0,"missing or leased persistent record #{id}") }
  app(:periodic,'account',1000);app(:live,'account',1001);app(:lobby,'lobby',1000)
  alice=login('Alice');ticket=alice.fetch('account_ticket'); fresh=login('New').fetch('account_ticket');login('Alice')
  list=servers(:live,ticket);check(list['servers'].map{|s| s['server_id']}==[999,1000,1002],'game service filtering / sorted directory');check(servers(:live,ticket,'other')['servers'].map{|s|s['server_id']}==[2000],'other game filter')
  check(list.fetch('services').any?{|s| s=={'name'=>'lobby','kind'=>'lobby','addr'=>url(:lobby)}},'lobby not a separate addressed service')
  post(:live,'servers',{'account_ticket'=>ticket,'service'=>'lobby'},ok:false)
  lr=get(:lobby,'/rooms?game='+GAME+'&mode=test',token:alice.fetch('game_token'));check(lr.code=='200' && JSON.parse(lr.body)['rooms']==[],"actual Lobby list: HTTP #{lr.code}")
  check(row(list,1002)['merged_into']==1000 && row(list,1002)['status']=='closed' && row(list,1002)['tags']==['ops-1002'],'alias not closed / redirected')
  check(list['recommended_server_id']==1000 && enter(:live,ticket,1002,'ws')['addr']=='ws://'+addr(:ws0)+'/static','fresh recommendation / alias static WS')
  check(servers(:live,ticket,'other','ws')['recommended_server_id']==0 && servers(:live,ticket,'other','tcp')['recommended_server_id']==2000,'WS recommendation included a TCP-only server')
  post(:live,'enter',{'account_ticket'=>ticket,'server_id'=>2000,'transport'=>'ws'},ok:false)
  metric(list,1000,'load',nil);metric(list,1000,'registered_roles',0)
  check(list['registered_known'] && list['registered']==2,'repeat login counted twice or registration unknown')
  puts 'PASS persistent unleased index/cards, alias, operator tags, game/Lobby filter, real Lobby token, fresh selection'
  app(:game0,'game',1000);app(:game1,'game',999)
  eventually('games heartbeat and live responder') do
    v=servers(:live,ticket); [1000,999].all?{|id| r=row(v,id);r['load_known'] && r['load']==0 && r['addr']==addr(id==1000 ? :game0 : :game1)}
  end
  check(enter(:live,ticket,1002,'ws')['addr']=='ws://'+addr('dynamicws0')+'/play','alias must use live host WS address')
  [1000,999].each { |id| check(lease("endpoints/#{id}").to_i!=0,"dynamic endpoint #{id} has no lease") }
  # The manager can report before TCP is serving: its first unknown sample is valid and must
  # not be coerced into zero. Synchronize on a *measured* heartbeat, then change online state.
  eventually('measured empty heartbeat on both games',60) do
    v=servers(:periodic,ticket);[999,1000].all? { |id| r=row(v,id);r['load_known'] && r['load']==0 }
  end
  v=servers(:periodic,ticket);metric(v,1000,'load',0);check(row(v,1000)['tags'].sort==%w[ephemeral ops-1000], 'operator and temporary tags')
  ctl('refresh-population','-game',GAME);v=servers(:periodic,ticket);check(v['registered_known'] && v['registered']==2,'snapshot baseline');metric(v,1000,'registered_roles',0)
  sample=row(v,1000).fetch('load_as_of_unix_ms');stamp=v.fetch('registered_as_of_unix_ms'); login('Visitor')
  auth=enter(:live,ticket,1000);check(auth['addr']==addr(:game0),'wrong addr in enter ticket'); held=connect(:alice,auth.fetch('ticket'))
  v=servers(:live,ticket);metric(v,1000,'load',1);metric(v,1002,'load',1);metric(v,1000,'registered_roles',1);metric(v,1002,'registered_roles',0)
  check(v['registered_known'] && v['registered']==3 && row(v,1000).fetch('role').fetch('player_id')>0,'real shared registration / role')
  # A new CLI process must dial the configured runtime. Assert the exact returned rows, not
  # a sum: an extra host row for the alias would double count the same connected player.
  cli=ctl('population','-mode','live','-game',GAME,'-sids','1000,1002')
  puts 'accountctl -config periodic.yaml population -mode live -game sidcheck -sids 1000,1002 => '+JSON.generate(cli)
  check(cli.values_at('mode','registered_known','registered')==['live',true,3],'CLI live registration differs')
  {'bound_roles'=>[[1000,true,1],[1002,true,0]],'online'=>[[1000,true,1]]}.each do |key,want|
    rows=cli.fetch(key)
    check(rows.map { |r| r.values_at('server_id','known','count') }==want && rows.all? { |r| r.fetch('as_of_unix_ms')>0 },"CLI #{key}: expected #{want.inspect}, got #{rows.inspect}")
  end
  running(:alice)
  check(row(v,1000)['tags'].include?('crowded') && row(v,1000)['status']=='open' && v['recommended_server_id']==1000 && servers(:live,fresh)['recommended_server_id']==999,'crowding/returning and least-online selection')
  shortcut=post(:live,'login',{'channel'=>'dev','open_id'=>'New','credential'=>'dev-local','game'=>GAME,'enter'=>{'service'=>'game'}}).fetch('enter')
  check(shortcut['server_id']==999 && shortcut['addr']==addr(:game1),'combined login and recommended enter used wrong realm')
  p=servers(:periodic,ticket);metric(p,1000,'load',0);metric(p,1000,'registered_roles',0)
  check(p['registered_known'] && p['registered']==2 && p['registered_as_of_unix_ms']==stamp && row(p,1000)['load_as_of_unix_ms']==sample,'periodic view silently refreshed')
  puts "PASS TCP-authenticated player: live registered 3, bound roles 1/0, one host online 1; periodic registered 2, roles 0, online 0; before/after registration ms=#{stamp}/#{p['registered_as_of_unix_ms']}, online ms=#{sample}/#{row(p,1000)['load_as_of_unix_ms']}"
  ctl('refresh-population','-game',GAME);p=servers(:periodic,ticket);metric(p,1000,'registered_roles',1)
  check(p['registered']==3 && p['registered_as_of_unix_ms']>stamp && servers(:periodic,fresh)['recommended_server_id']==999,'refreshed role snapshot and fewest-roles policy')
  held.close; eventually('real disconnect') { r=row(servers(:live,ticket),1000);r['load_known'] && r['load']==0 && !r['tags'].include?('crowded') }
  # A signed ticket alone is not admission. Refuse new role creation on maintenance, then prove
  # the same endpoint still admits the returning player and the accountctl edit kept operator tags.
  ctl('upsert-server','-service','game','-sid','1000','-status','maintenance')
  check(row(servers(:live,fresh),1000)['status']=='maintenance','online account missed operator update')
  denied=enter(:live,fresh,1000).fetch('ticket')
  check(cmd(path('player'),addr(:game0),'refused',stdin:denied+"\n").strip=='refused','maintenance admitted new player')
  check(row(servers(:live,fresh),1000)['role'].nil?, 'refused handshake created a role')
  returning=connect(:returning,enter(:live,ticket,1000).fetch('ticket'));returning.close
  ctl('upsert-server','-service','game','-sid','1000','-status','open')
  puts 'PASS operator maintenance propagated to account admission: refused new TCP player, admitted existing player'
  # SIGKILL: no callback. Require lease still present after exit, then natural expiry in real time.
  stop(:game1,'KILL');check(lease('endpoints/999').to_i!=0,'expected outstanding lease immediately after crash')
  eventually('natural expiry',15) { lease('endpoints/999').nil? }
  # Graceful stop while lease has plenty of time left. Use only the real manager, no etcd delete.
  check(lease('endpoints/1000').to_i!=0,'expected active lease');start=clock;stop(:game0,'TERM',45)
  check(lease('endpoints/1000').nil? && clock-start<45,'graceful withdrawal not before one advertised interval')
  [:periodic,:live].each do |which|
    tcp=servers(which,ticket);ws=servers(which,ticket,'game','ws')
    [999,1000,1002].each do |id|
      i=id==999 ? 1 : 0; r=row(tcp,id);metric(tcp,id,'load',nil)
      check(r['tags']==["ops-#{id}"] && r['addr']==addr("static#{i}".to_sym) && row(ws,id)['addr']=='ws://'+addr("ws#{i}".to_sym)+'/static',"#{which} #{id}: dynamic fields survived or fallback unavailable")
      check(lease("servers/#{id}")==0,"#{id} card lost on expiry")
    end
    {'tcp'=>tcp,'ws'=>ws}.each do |transport,v|
      x=enter(which,ticket,1002,transport);check(x['server_id']==1002 && x['serving_server_id']==1000 && x['addr']==row(v,1002)['addr'],'alias enter fallback')
    end
  end
  puts 'PASS real lease expiry after crash, explicit withdrawal before TTL, unknown vs measured zero, persistent per-alias tags, static TCP/WS in list and enter'
  stop(:periodic); cfg=YAML.load_file(path('periodic.yaml'));cfg['account']['population_refresh_interval']='4s';configure(:periodic,cfg);app(:periodic,'account',1000)
  p=servers(:periodic,ticket);check(p['registered_known'] && p['registered']==3,'replica restart lost counts');login('Timer')
  check(servers(:live,ticket)['registered']==4,'fourth account missing from live')
  eventually('automatic account refresh',12) do
    refreshed=servers(:periodic,ticket);refreshed['registered_known'] && refreshed['registered']==4 && refreshed['registered_as_of_unix_ms']>p['registered_as_of_unix_ms']
  end
  puts 'PASS periodic timer published registration 4 after replica restart without an admin refresh'
ensure
  @cleaning=true
  @pids.keys.reverse_each { |name| stop(name,'TERM',8) }
  check(@pids.empty?,'child processes not reaped')
  FileUtils.remove_entry_secure(WORK)
  check(!File.exist?(WORK),'scratch still exists')
  puts 'CLEANUP: all owned processes reaped and private scratch removed'
end
