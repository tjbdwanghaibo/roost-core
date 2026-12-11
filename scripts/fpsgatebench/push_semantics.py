"""Distinguish local one-way NATS publication from historical terminal Gate ACKs."""

def push_proof(part, seat):
    mode = part.get('PushCompletion', 'matched_gate_ack')
    if mode == 'local_nats_publish':
        if seat.get('PushACK') or seat.get('PushACKBodyBytes'):
            raise ValueError('local publication cannot also be a per-frame Gate ACK')
        return seat['PushPublished'], seat['PushPublishedBodyBytes']
    if mode != 'matched_gate_ack':
        raise ValueError('unknown state transport completion: ' + str(mode))
    return seat['PushACK'], seat['PushACKBodyBytes']
