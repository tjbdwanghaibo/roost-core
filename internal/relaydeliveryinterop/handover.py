"""A room per promotion. The controller never speaks the delivery protocol."""

def check(condition, why):
    if not condition:
        raise RuntimeError(why)


def score(n):
    return n * (n + 1) // 2


def four(n):
    return n.to_bytes(4, 'big').hex()


def field(row, key):
    return int(row['meta'].get(key, 0))


def message(r, who, kind):
    return r.get('type') == 'message' and r.get('who') == who and r.get('kind') == kind


def receipt(r, who, code, stream=None, cursor=None, request=None, epoch=None):
    if not message(r, who, 12):
        return False
    m = r['meta']
    return (m.get('code') == code and (stream is None or m.get('stream') == stream)
            and (cursor is None or field(r, 'cursor') == cursor)
            and (epoch is None or field(r, 'epoch') == epoch)
            and (request is None or m.get('request') == request))


def effects(actor, who):
    return [r for r in actor.rows if message(r, who, 2) and r['meta'].get('stream') == 'arena']


def event_tuple(r):
    m = r['meta']
    return (m.get('msg'), m.get('request'), field(r, 'cursor'), r['body'], int(r['book']), field(r, 'generation'))


def shot(n):
    return (4101, 'shot-'+str(n), n, f'00ff{n:02x}', n, 1)


def handover_round(w, Actor, open_room, candidate, slow):
    """slow is an interrupted member. Without one, exercise gap after a short, nonzero checkpoint."""
    phase = 'paged' if slow else 'gap'
    logs = w/(phase+'-'+candidate)
    logs.mkdir(exist_ok=True)
    actors, markers = [], []

    def start(name, args):
        actor = Actor(name,args,logs)
        actors.append(actor)
        return actor

    completed = False
    try:
        host, initial, seats = open_room(w,start)
        target, slot, _, _ = seats[candidate]
        old = int(initial['epoch']); term = old+1
        base, tail = 5, (145 if slow else 15)
        if slow:
            check(tail-base > initial['queueFrames']//8, 'tail must exceed the production restore page')
        else:
            target.cmd('expect-gap')

        def change(actor, who, self_host):
            return actor.wait('granted host in next term',lambda r:
                r['type']=='changed' and r['who']==who and int(r['epoch'])==term
                and r['slot']==slot and r['self']==self_host)

        def application(who, n):
            a = seats[who][0]
            return a.wait(f'{who} applied arena {n}', lambda r:
                message(r,who,2) and r['meta'].get('stream')=='arena' and field(r,'cursor')==n and r['book']==n)

        # Honest handover before the first checkpoint, followed by useful old-host gameplay.
        cursor = host.cmd('transfer '+str(slot))
        host.wait('old host needs a checkpoint',lambda r:receipt(r,'host','need_checkpoint',epoch=old),cursor)

        def publish(first, last):
            # One normal operation per receipt, never a bulk frame or a bypass of the service budget.
            for n in range(first,last+1):
                cursor = host.cmd('event '+str(n))
                host.wait(f'old host committed {n}',lambda r:
                    receipt(r,'host','committed',cursor=n,request='shot-'+str(n),epoch=old),cursor)

        publish(1,base)
        cursor = host.cmd('checkpoint '+str(base))
        host.wait('query result after checkpoint',lambda r:receipt(r,'host','committed',request='shot-'+str(base),epoch=old),cursor)
        check(not any(message(r,'host',12) and r['meta'].get('code') in ('rejected','capacity','too_big','stale')
                      for r in host.rows[cursor:]),'checkpoint refused before later query result')
        if slow:
            # 20 offline events, but a seat Resume returns only 16 at a time. Stop inside
            # the FIRST real replay callback, before even its first event has taken effect.
            before = tail-20
            a, old_slot, tr, ordinal = seats[slow]
            publish(base+1,before)
            application(slow,before)
            a.cmd('hold '+str(before+1))
            cursor = len(a.rows); hc = host.cmd(f'drop {tr} {ordinal}')
            a.wait('member socket closed',lambda r:r['type']=='disconnected' and r['who']==slow,cursor)
            host.wait('original host observed retained seat leave',lambda r:r['type']=='left' and r['who']=='host' and r['slot']==old_slot,hc)
            publish(before+1,tail)
            application(candidate,tail)
            # rejoin checks both slot and incarnation in the application process itself.
            cursor = a.cmd('rejoin')
            held = a.wait('old-term replay blocked inside gameplay',lambda r:r['type']=='held' and r['who']==slow,cursor)
            check(int(held['epoch'])==old and int(held['cursor'])==before+1 and held['book']==before,'not paused on first offline event')
            index = host.cmd('mark '+tr)
            accepted = host.wait('rejoined socket count',lambda r:r['type']=='mark',index)['n']
        else:
            publish(base+1,tail)
            application(candidate,tail)

        host.cmd('transfer '+str(slot))
        change(target,candidate,True)
        change(host,'host',False)
        # These are callbacks on the real client, not predictions from the number sent by the writer.
        history = [r for r in target.rows if r.get('type')=='authority']
        check(len(history)==1+tail-base, f'{candidate}: wrong number of authority effects')
        cp, *replays = history
        check(cp['kind']==9 and field(cp,'cursor')==base and cp['body']==four(score(base))
              and int(cp['restored'])==base and cp['score']==score(base), 'wrong applied checkpoint')
        for r in history:
            check(r['meta'].get('stream')=='authority' and field(r,'epoch')==term and field(r,'generation')==1,
                  'wrong authority identity or term')
        for n, r in enumerate(replays,base+1):
            m = r['meta']
            check((r['kind'], m.get('code'), m.get('msg'), m.get('request'), field(r,'cursor'), r['body'], int(r['restored']), r['score'])
                  ==(2,'arena',4101,'shot-'+str(n),n,f'00ff{n:02x}',n,score(n)),f'{candidate}: bad authority operation {n}')
        applied = [event_tuple(r) for r in effects(target,candidate)]
        check(applied==[shot(n) for n in range(1,tail+1)],'candidate seat book and authority book were conflated')
        trace = list(target.rows)
        boundaries = [i for i,r in enumerate(trace) if receipt(r,candidate,'caught_up','authority',tail,epoch=term)]
        readies = [i for i,r in enumerate(trace) if r.get('type')=='ready-sent' and int(r['epoch'])==term and int(r['cursor'])==tail and r['score']==score(tail)]
        check(len(boundaries)==len(readies)==1 and boundaries[0]<readies[0], 'unproven or repeated authority boundary')
        check(not any(receipt(r,candidate,'resume_page','authority') for r in trace), 'unexpected seat page on authority stream')
        if slow:
            check([event_tuple(r) for r in effects(a,slow)]==[shot(n) for n in range(1,before+1)],
                  'member was no longer held at old cursor when new host was granted')
            a.cmd('release')
            change(a,slow,False)
            a.wait('old-term replay page',lambda r:receipt(r,slow,'resume_page','arena',before+16,epoch=old),cursor)
            a.wait('new-term catch-up from same socket',lambda r:receipt(r,slow,'caught_up','arena',tail,epoch=term) and r['book']==tail,cursor)
        else:
            gaps = [i for i,r in enumerate(trace) if receipt(r,candidate,'gap','authority',base,epoch=term)]
            check(len(gaps)==1 and boundaries[0]<gaps[0]<readies[0], 'did not observe original boundary, then gap, then Ready')

        # The input of this command is NOT a score or a cursor. The newly granted authority
        # derives the goal from the checkpoint + operations gameplay actually replayed.
        n = tail+1
        cur = target.cmd('commit-next')
        target.wait('new authority committed goal',lambda r:receipt(r,candidate,'committed',cursor=n,request='goal-'+str(n),epoch=term),cur)
        for who,(member,*_) in seats.items():
            if who==candidate:
                continue
            application(who,n)
            member.wait('acknowledged application of new goal',lambda r:receipt(r,who,'applied','arena',n,epoch=term))
            rows = effects(member,who)
            want = [shot(i) for i in range(1,n)]+[(4101,'goal-'+str(n),n,four(score(n)),n,1)]
            check([event_tuple(r) for r in rows]==want and field(rows[-1],'epoch')==term,
                  f'{who}: wrong or repeated effect after replay-to-new-host goal')
            change(member,who,False)
        if slow:
            index=host.cmd('mark '+tr)
            check(host.wait('final socket count',lambda r:r['type']=='mark',index)['n']==accepted,
                  'member opened an additional socket during handover')
            markers.append(f'MEMBER_TERM {slow} seat={old_slot} held={before} old-page={before+16} new-caught-up={tail} applied=1..{n} once')
            markers.append(f'CANDIDATE_TAIL {candidate} checkpoint={base} tail-effects={tail-base} granted-epoch={term} committed={n} observed-score={score(n)}')
            markers.append(f'GO_APPLIED after-{candidate} arena=1..{n} once score={score(n)}')
            markers.append(f'NO_CHECKPOINT before-{candidate} refused original-host-committed={base}')
        else:
            markers.append(f'CANDIDATE_GAP {candidate} boundary={tail} gap={base} then-ready={tail} granted-epoch={term} committed={n} observed-score={score(n)}')
        for who,(member,*_) in seats.items():
            check(sum(r['type']=='disconnected' and r.get('who')==who for r in member.rows)==int(who==slow),
                  f'{who}: unexpected disconnection')
        check(not any(r.get('type')=='error' for actor in actors for r in actor.rows), 'unexpected SDK error')
        completed=True
    finally:
        exits = {a.name:a.stop() for a in reversed(actors)}
        if completed:
            check(all(x==0 for x in exits.values()),'participant failed on exit: '+str(exits))
    for marker in markers:
        print(marker,flush=True)
