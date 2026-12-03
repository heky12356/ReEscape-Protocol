import { act, renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { adminApi } from "../api/adminApi";
import { useAdminPanel } from "./useAdminPanel";

vi.mock("../api/adminApi", () => ({
  adminApi: {
    getConfig: vi.fn(),
    updateConfig: vi.fn(),
    getAIProfile: vi.fn(),
    getLogFiles: vi.fn(),
    getLogContent: vi.fn(),
    getImageAssets: vi.fn(),
    getTools: vi.fn(),
    getEvents: vi.fn(),
    getHealth: vi.fn(),
    getReady: vi.fn(),
  },
}));

beforeEach(() => {
  vi.resetAllMocks();
  adminApi.getConfig.mockResolvedValue({ aiProfiles: [], characterOptions: [] });
  adminApi.getLogFiles.mockResolvedValue({ files: [{ name: "application" }] });
  adminApi.getLogContent.mockResolvedValue({ file: "application", content: "" });
  adminApi.getImageAssets.mockResolvedValue({ assets: [] });
  adminApi.getTools.mockResolvedValue({ tools: [] });
  adminApi.getEvents.mockResolvedValue({ events: [] });
  adminApi.getHealth.mockResolvedValue({ checks: {} });
  adminApi.getReady.mockResolvedValue({ checks: {} });
});

describe("admin panel log files", () => {
  it.each([
    { files: [{ name: "application" }] },
    [{ name: "application" }],
  ])("loads log lists without breaking array consumers: %j", async (response) => {
    adminApi.getLogFiles.mockResolvedValue(response);
    const { result } = renderHook(() => useAdminPanel());

    await waitFor(() => {
      expect(result.current.logFiles).toEqual([{ name: "application" }]);
    });
    expect(result.current.selectedLogFile).toBe("application");
    expect(result.current.logFiles.slice(0, 5).map((file) => file.name)).toEqual(["application"]);
    expect(adminApi.getLogContent).toHaveBeenCalledWith("application", 200);
  });
});

describe("model adapter profile settings", () => {
  it("saves explicit image disable and clears rules when switching profiles", async () => {
    const rules = [{ model: "deepseek-*", imageInput: false }];
    adminApi.getConfig.mockResolvedValue({ aiProfile: "vision", aiProfiles: ["vision", "other"], aiModelAdapters: rules, characterOptions: [] });
    adminApi.updateConfig.mockResolvedValue({});
    adminApi.getAIProfile.mockResolvedValue({ name: "other", aiModel: "other-model", aiModelAdapters: [] });
    const { result } = renderHook(() => useAdminPanel());
    await waitFor(() => expect(result.current.config.aiModelAdapters).toEqual(rules));
    await act(async () => { await result.current.saveConfig(); });
    expect(adminApi.updateConfig).toHaveBeenLastCalledWith(expect.objectContaining({ aiModelAdapters: rules }));
    await act(async () => { await result.current.loadAIProfile("other"); });
    expect(result.current.config.aiModelAdapters).toEqual([]);
    await act(async () => { await result.current.saveConfig(); });
    expect(adminApi.updateConfig).toHaveBeenLastCalledWith(expect.objectContaining({ aiProfile: "other", aiModelAdapters: [] }));
  });
});
