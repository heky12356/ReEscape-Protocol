import { renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { adminApi } from "../api/adminApi";
import { useAdminPanel } from "./useAdminPanel";

vi.mock("../api/adminApi", () => ({
  adminApi: {
    getConfig: vi.fn(),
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
