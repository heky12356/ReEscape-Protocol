import { fireEvent, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { SessionRequests } from './SessionRequests';
import { adminApi } from '../api/adminApi';
vi.mock('../api/adminApi', () => ({
  adminApi: {
    getSessionRequests: vi.fn(),
    getSessionRequest: vi.fn()
  }
}));
it('loads request bodies only when selected and scopes the lookup to the session', async () => {
  adminApi.getSessionRequests.mockResolvedValue({
    requests: [{
      id: 'r1',
      task: 'reply',
      model: 'test-model',
      createdAt: 'now',
      completedAt: 'done',
      error: ''
    }],
    nextBefore: 0
  });
  adminApi.getSessionRequest.mockResolvedValue({
    request: {
      model: 'test-model',
      messages: [{
        role: 'user',
        content: '群聊正文'
      }]
    },
    response: {
      id: 'response1'
    },
    error: ''
  });
  render(<SessionRequests id="group:42" />);
  fireEvent.click(await screen.findByRole('button', {
    name: /test-model/
  }));
  expect(await screen.findByText(/群聊正文/)).toBeInTheDocument();
  expect(adminApi.getSessionRequest).toHaveBeenCalledWith('group:42', 'r1', expect.objectContaining({
    signal: expect.any(AbortSignal)
  }));
});
