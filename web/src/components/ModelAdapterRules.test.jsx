import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ModelAdapterRules } from "./ModelAdapterRules";

describe("model adapter overrides", () => {
  it("keeps image auto detection distinct from explicit enable and disable", () => {
    const onChange = vi.fn();
    const rules = [{ model: "gateway-*", adapter: "deepseek" }];
    render(<ModelAdapterRules rules={rules} onChange={onChange} />);
    const input = screen.getByLabelText("图片输入 1");
    expect(input).toHaveValue("auto");
    fireEvent.change(input, { target: { value: "false" } });
    expect(onChange).toHaveBeenLastCalledWith([{ ...rules[0], imageInput: false }]);
    fireEvent.change(input, { target: { value: "true" } });
    expect(onChange).toHaveBeenLastCalledWith([{ ...rules[0], imageInput: true }]);
    fireEvent.change(input, { target: { value: "auto" } });
    expect(JSON.parse(JSON.stringify(onChange.mock.lastCall[0]))).toEqual(rules);
  });

  it("adds and removes rules", () => {
    const onChange = vi.fn();
    const { rerender } = render(<ModelAdapterRules rules={[]} onChange={onChange} />);
    fireEvent.click(screen.getByRole("button", { name: "添加模型适配规则" }));
    expect(onChange).toHaveBeenLastCalledWith([{ model: "", adapter: "auto" }]);
    rerender(<ModelAdapterRules rules={[{ model: "deepseek-*" }]} onChange={onChange} />);
    fireEvent.click(screen.getByRole("button", { name: "移除规则 1" }));
    expect(onChange).toHaveBeenLastCalledWith([]);
  });
});
