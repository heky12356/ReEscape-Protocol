import { useCallback, useState } from 'react';
import { adminApi } from '../api/adminApi';
import { useStateQuery } from '../hooks/useStateQuery';
export function GroupObservations({
  id
}) {
  const [open, setOpen] = useState(false);
  const [after, setAfter] = useState(0);
  const load = useCallback(signal => adminApi.getGroupObservations(id, after, {
    signal
  }), [id, after]);
  const result = useStateQuery(JSON.stringify(['observations', id, after]), load, open);
  return <details className="group-learning-detail" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>群原始消息与附件资料</summary>
    {result.loading && <p>正在读取原始资料…</p>}
    {result.error && <p role="alert">{result.error.message}</p>}
    {result.data?.events.map(event => <article key={event.sequence}>
      <p>{event.at} · {event.nickname || event.role} · {event.user_id} · 消息 {event.message_id}</p>
      <pre>{JSON.stringify(event, null, 2)}</pre>
    </article>)}
    {result.data?.events.length === 0 && <p>没有原始群资料。</p>}
    {result.data?.nextAfter > 0 && <button className="btn-ghost" onClick={() => setAfter(result.data.nextAfter)}>下一批原始消息</button>}
    {after > 0 && <button className="btn-ghost" onClick={() => setAfter(0)}>回到最早</button>}
  </details>;
}
