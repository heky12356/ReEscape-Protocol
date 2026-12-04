import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, expect, it, vi } from 'vitest';
import { GroupSettings } from './GroupSettings';
import { adminApi } from '../api/adminApi';
vi.mock('../api/adminApi', () => ({
  adminApi: {
    getGroupConfig: vi.fn(),
    saveGroupConfig: vi.fn(),
    getLearnedStyles: vi.fn(),
    getPersonalityChanges: vi.fn(),
    setPersonalityStatus: vi.fn()
  }
}));
const defaults = {
  styleLearningEnabled: true,
  groups: [],
  excludedUsers: [],
  personalityFields: ['tone'],
  learningEnabled: true,
  useExpressions: true,
  autonomous: false,
  shareExpressions: false,
  learnBatchSize: 30,
  learnIntervalSeconds: 300,
  decisionIntervalSeconds: 15,
  cooldownSeconds: 90,
  threadFollowupWindowSeconds: 120,
  maxRepliesPerHour: 6,
  personalityMode: 'off'
};
beforeEach(() => {
  vi.resetAllMocks();
  adminApi.getGroupConfig.mockResolvedValue(defaults);
  adminApi.getLearnedStyles.mockResolvedValue({
    styles: []
  });
  adminApi.getPersonalityChanges.mockResolvedValue({
    changes: []
  });
  adminApi.saveGroupConfig.mockImplementation(async c => c);
});
it('saves explicit groups and independently configured learning and participation', async () => {
  render(<GroupSettings />);
  await screen.findByText('后台自动学习');
  fireEvent.change(screen.getByLabelText('新增群号'), {
    target: {
      value: '123456'
    }
  });
  fireEvent.click(screen.getByText('添加群'));
  expect(screen.getByLabelText('123456 observe')).toBeChecked();
  expect(screen.getByLabelText('123456 learn')).toBeChecked();
  expect(screen.getByLabelText('123456 participate')).not.toBeChecked();
  fireEvent.click(screen.getByLabelText('模型自主参与'));
  fireEvent.click(screen.getByLabelText('123456 participate'));
  fireEvent.change(screen.getByLabelText('排除学习的成员（逗号分隔）'), {
    target: {
      value: '42, 43'
    }
  });
  fireEvent.change(screen.getByLabelText('人格修改'), {
    target: {
      value: 'suggest'
    }
  });
  fireEvent.change(screen.getByLabelText('每小时自主发言上限（0 为不限）'), {
    target: {
      value: '0'
    }
  });
  fireEvent.click(screen.getByText('保存群聊设置'));
  await waitFor(() => expect(adminApi.saveGroupConfig).toHaveBeenCalledWith(expect.objectContaining({
    autonomous: true,
    excludedUsers: [42, 43],
    maxRepliesPerHour: 0,
    personalityMode: 'suggest',
    groups: [{
      id: 123456,
      observe: true,
      learn: true,
      useExpressions: true,
      participate: true
    }]
  })));
  expect(await screen.findByRole('status')).toHaveTextContent('已保存并生效');
});
