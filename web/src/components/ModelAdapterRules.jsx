import { InputField, SelectField } from "./common/FormField";

export function ModelAdapterRules({ rules, onChange }) {
  const items = Array.isArray(rules) ? rules : [];
  const update = (index, patch) => onChange(items.map((rule, i) => i === index ? { ...rule, ...patch } : rule));

  return (
    <div className="stack compact">
      <p className="field-hint">默认按模型名称自动识别。精确型号优先于通配规则；同级规则按从上到下匹配。支持 *，也可匹配带服务商前缀的模型名。</p>
      {items.map((rule, index) => (
        <div className="form-grid" key={index}>
          <InputField
            label={`模型匹配 ${index + 1}`}
            value={rule.model}
            placeholder="deepseek-ai/DeepSeek-V4.1-Flash"
            onChange={(model) => update(index, { model })}
          />
          <SelectField
            label={`请求适配 ${index + 1}`}
            value={rule.adapter || "auto"}
            options={["auto", "deepseek", "openai"]}
            optionLabels={{ auto: "自动识别", deepseek: "DeepSeek", openai: "OpenAI 兼容" }}
            onChange={(adapter) => update(index, { adapter })}
          />
          <SelectField
            label={`图片输入 ${index + 1}`}
            value={typeof rule.imageInput === "boolean" ? String(rule.imageInput) : "auto"}
            options={["auto", "true", "false"]}
            optionLabels={{ auto: "自动判断", true: "启用", false: "禁用" }}
            onChange={(value) => update(index, { imageInput: value === "auto" ? undefined : value === "true" })}
          />
          <button className="btn-ghost" type="button" onClick={() => onChange(items.filter((_, i) => i !== index))}>移除规则 {index + 1}</button>
        </div>
      ))}
      <button className="btn-ghost" type="button" onClick={() => onChange([...items, { model: "", adapter: "auto" }])}>添加模型适配规则</button>
    </div>
  );
}
