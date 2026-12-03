import { useCallback, useState } from 'react';
import { adminApi } from '../api/adminApi';
import { useStateQuery } from '../hooks/useStateQuery';
export function SessionRequests({
  id
}) {
  const [before, setBefore] = useState(0),
    [selected, setSelected] = useState(''),
    [revision, setRevision] = useState(0);
  const load = useCallback(signal => adminApi.getSessionRequests(id, {
    before,
    limit: 20
  }, {
    signal
  }), [id, before]);
  const page = useStateQuery(JSON.stringify(['requests', id, before, revision]), load);
  const loadDetail = useCallback(signal => selected ? adminApi.getSessionRequest(id, selected, {
    signal
  }) : Promise.resolve(null), [id, selected]);
  const detail = useStateQuery(JSON.stringify(['request', id, selected, revision]), loadDetail);
  return <section className="conversation" aria-label="LLM 请求记录"><div className="conversation-heading"><div><h4>LLM 请求 JSON</h4><p>查看本 session 的回复、压缩摘要、表达学习和参与判断请求，以及返回结果。</p></div><button className="btn-ghost" onClick={() => {
        setBefore(0);
        setRevision(v => v + 1);
      }}>刷新请求</button></div>
    {page.loading && <p>正在读取请求…</p>}{page.error && <p role="alert">{page.error.message}</p>}
    <div className="request-list">{page.data?.requests.map(r => <button key={r.id} className={`btn-ghost ${r.id === selected ? 'active' : ''}`} onClick={() => setSelected(r.id)}>{r.createdAt} · {r.task} · {r.model} · {r.error ? '失败' : r.completedAt ? '完成' : '进行中'}</button>)}</div>
    {page.data?.requests.length === 0 && <p>此 session 暂无已记录请求。</p>}
    {page.data?.nextBefore > 0 && <button className="btn-ghost" onClick={() => setBefore(page.data.nextBefore)}>更早的请求</button>}
    {before > 0 && <button className="btn-ghost" onClick={() => setBefore(0)}>回到最新</button>}
    {detail.loading && <p>正在读取 JSON…</p>}{detail.error && <p role="alert">{detail.error.message}</p>}
    {detail.data && <div className="request-json"><h5>请求体</h5><pre>{JSON.stringify(detail.data.request, null, 2)}</pre><details><summary>响应与错误</summary><pre>{JSON.stringify({
            response: detail.data.response,
            error: detail.data.error
          }, null, 2)}</pre></details></div>}
  </section>;
}
