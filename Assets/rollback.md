```mermaid
sequenceDiagram
    participant A as Admin browser
    participant S1 as Server 1
    participant R as Redis
    participant S2 as Server 2
    participant U as User browser

    A->>S1: POST /api/login (password)
    S1-->>A: signed session cookie
    A->>S1: POST /api/rollback {target_id} + cookie
    Note over S1: requireAdmin checks cookie signature

    S1->>R: SET canvas:rollback_lock token NX PX 10s
    R-->>S1: OK (else 409: rollback in progress)
    loop every 3s while working
        S1->>R: renew lock if token matches
    end

    U->>S2: draw pixel
    S2->>R: Lua: lock exists?
    R-->>S2: -1 (rejected)
    S2-->>U: error "canvas rollback is in progress"

    S1->>R: clone active v1 → staging v2
    S1->>R: XREVRANGE events newer than target
    loop each event, newest first
        alt pixel
            S1->>R: SETRANGE v2 pixel = prev_color
        else chunk_added
            S1->>R: DEL v2 chunk, SREM from v2 chunks
        end
    end

    S1->>R: Lua: token still mine? active still v1?<br/>SET active_version = v2, XADD rollback event
    alt success
        S1->>R: DEL lock (if token matches)
        S1->>R: PUBLISH pixels {"type":"rollback"}
        R-->>S1: message
        R-->>S2: message
        S2-->>U: rollback
        Note over U: toast + reload all chunks from v2
        S1-->>A: 200 rolled_back
    else any step failed (defer)
        S1->>R: discard staging v2
        S1->>R: DEL lock (if token matches)
        S1-->>A: 4xx / 500
    end
```