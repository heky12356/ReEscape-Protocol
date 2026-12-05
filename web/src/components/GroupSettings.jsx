import { useEffect, useState } from 'react';
import { adminApi } from '../api/adminApi';
import { Panel } from './common/Panel';
const switches = [['styleLearningEnabled', '表达学习总开关（含私聊）'], ['learningEnabled', '后台自动学习'], ['useExpressions', '使用习得表达'], ['autonomous', '模型自主参与'], ['shareExpressions', '共享允许迁移的群表达']];
const numbers = [['learnBatchSize', '每批学习消息数', 2, 100], ['learnIntervalSeconds', '学习间隔（秒）', 5, 86400], ['decisionIntervalSeconds', '参与判断间隔（秒）', 2, 3600], ['cooldownSeconds', '自主回复冷却（秒）', 0, 86400], ['threadFollowupWindowSeconds', '同线程续话窗口（秒）', 0, 120], ['maxRepliesPerHour', '每小时自主发言上限（0 为不限）', 0, null]];
export function GroupSettings() {
  const [config, setConfig] = useState(null),
    [error, setError] = useState(''),
    [status, setStatus] = useState(''),
    [saving, setSaving] = useState(false),
    [newID, setNewID] = useState('');
  const [styles, setStyles] = useState([]),
    [changes, setChanges] = useState([]),
    [excluded, setExcluded] = useState('');
  const refresh = async signal => {
    const results = await Promise.allSettled([adminApi.getLearnedStyles({
      signal
    }), adminApi.getPersonalityChanges({
      signal
    })]);
    if (signal?.aborted) return;
    if (results[0].status === 'fulfilled') setStyles(results[0].value.styles);
    if (results[1].status === 'fulfilled') setChanges(results[1].value.changes);
  };
  useEffect(() => {
    const controller = new AbortController();
    adminApi.getGroupConfig({
      signal: controller.signal
    }).then(c => {
      setConfig(c);
      setExcluded(c.excludedUsers.join(','));
    }).catch(e => {
      if (e.name !== 'AbortError') setError(e.message);
    });
    void refresh(controller.signal);
    return () => controller.abort();
  }, []);
  const update = (key, value) => {
    setConfig(c => ({
      ...c,
      [key]: value
    }));
    setStatus('');
  };
  const save = async () => {
    setSaving(true);
    setError('');
    try {
      const ids = excluded.split(/[,，\s]+/).filter(Boolean).map(Number);
      if (ids.some(id => !Number.isSafeInteger(id) || id <= 0)) throw new Error('排除成员必须填写有效 QQ 号');
      setConfig(await adminApi.saveGroupConfig({
        ...config,
        excludedUsers: ids
      }));
      setStatus('群聊设置已保存并生效');
    } catch (e) {
      setError(e.message);
    } finally {
      setSaving(false);
    }
  };
  const changeStatus = async (id, state) => {
    try {
      await adminApi.setPersonalityStatus(id, state);
      await refresh();
    } catch (e) {
      setError(e.message);
    }
  };
  return <Panel eyebrow="GROUP LEARNING" title="群观察、表达学习与自主参与" subtitle="允许观察的群会持续保存消息；沉默不影响后台学习。运行数据统一保存在 SQLite。">
    {error && <p role="alert">{error}</p>}{status && <p role="status">{status}</p>}
    {!config ? <p>正在读取群聊设置…</p> : <>
      <div className="form-grid">{switches.map(([key, label]) => <label key={key} className="group-switch"><input type="checkbox" checked={!!config[key]} onChange={e => update(key, e.target.checked)} />{label}</label>)}</div>
      <p>被 @ 或引用机器人消息会触发回应。自主参与由模型判断，并受冷却和发言上限约束。</p>
      <div className="group-table-scroll"><table className="group-settings-table"><thead><tr><th>群号</th><th>观察保存</th><th>允许学习</th><th>使用表达</th><th>自主参与</th><th>操作</th></tr></thead><tbody>{config.groups.map((g, i) => <tr key={g.id}><td className="mono">{g.id}</td>{['observe', 'learn', 'useExpressions', 'participate'].map(key => <td key={key}><input type="checkbox" aria-label={`${g.id} ${key}`} checked={!!g[key]} onChange={e => update('groups', config.groups.map((item, j) => i === j ? {
                  ...item,
                  [key]: e.target.checked
                } : item))} /></td>)}<td><button className="btn-ghost" onClick={() => update('groups', config.groups.filter((_, j) => j !== i))}>移除</button></td></tr>)}</tbody></table></div>
      <div className="group-add"><input aria-label="新增群号" placeholder="输入允许接入的群号" inputMode="numeric" value={newID} onChange={e => setNewID(e.target.value)} /><button className="btn-ghost" onClick={() => {
          const id = Number(newID);
          if (!Number.isSafeInteger(id) || id <= 0 || config.groups.some(g => g.id === id)) {
            setError('请输入未添加的有效群号');
            return;
          }
          update('groups', [...config.groups, {
            id,
            observe: true,
            learn: true,
            useExpressions: true,
            participate: false
          }]);
          setNewID('');
          setError('');
        }}>添加群</button></div>
      <div className="form-grid">{numbers.map(([key, label, min, max]) => <label key={key}>{label}<input type="number" min={min} max={max} value={config[key]} onChange={e => update(key, Number(e.target.value))} /></label>)}
        <label>排除学习的成员（逗号分隔）<input value={excluded} onChange={e => {
            setExcluded(e.target.value);
            setStatus('');
          }} /></label>
        <label>人格修改<select value={config.personalityMode} onChange={e => update('personalityMode', e.target.value)}><option value="off">关闭</option><option value="suggest">仅形成候选，可手动采纳</option><option value="auto">稳定证据允许自动采纳</option></select></label>
      </div>
      <fieldset><legend>允许调整的人格字段</legend>{[['tone', '语气'], ['style', '表达风格'], ['habits', '习惯'], ['interests', '兴趣'], ['traits', '性格特征']].map(([key, label]) => <label key={key} className="group-switch"><input type="checkbox" checked={config.personalityFields.includes(key)} onChange={e => update('personalityFields', e.target.checked ? [...config.personalityFields, key] : config.personalityFields.filter(f => f !== key))} />{label}</label>)}</fieldset>
      <button className="btn-primary" disabled={saving} onClick={save}>{saving ? '正在保存…' : '保存群聊设置'}</button>
    </>}
    <details className="group-learning-detail"><summary>表达资料与来源（{styles.length}）</summary><button className="btn-ghost" onClick={() => refresh()}>刷新学习结果</button>{styles.map(s => <article key={s.id}><strong>{s.rule}</strong><p>{s.session_id} · {s.status} · v{s.version} · {s.evidence?.length || 0} 条证据</p><pre>{JSON.stringify(s, null, 2)}</pre></article>)}</details>
    <details className="group-learning-detail"><summary>人格调整与版本（{changes.length}）</summary>{changes.map(c => <article key={c.id}><strong>{c.field}：{c.value}</strong><p>{c.reason} · {c.status} · v{c.version} · 来源群 {c.sourceGroupId}</p>{c.status !== 'active' && <button className="btn-ghost" onClick={() => changeStatus(c.id, 'active')}>采纳此版本</button>}{c.status !== 'rejected' && <button className="btn-ghost" onClick={() => changeStatus(c.id, 'rejected')}>停用</button>}</article>)}</details>
  </Panel>;
}
