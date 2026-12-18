/*
Copyright (C) 2025 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

import React, { useState } from 'react';
import { Button, Modal, Typography } from '@douyinfe/semi-ui';
import { API, isAdmin, showError } from '../../../helpers';
import { IconEyeOpened } from '@douyinfe/semi-icons';
import CompactModeToggle from '../../common/ui/CompactModeToggle';

const { Text } = Typography;

const TaskSettlement = ({ t, refresh }) => {
  const [loading, setLoading] = useState(false);
  const [summary, setSummary] = useState(null);
  const canApply =
    summary &&
    !summary.applied &&
    ((summary.count > 0 && summary.quota > 0) ||
      (summary.charge_count > 0 && summary.charge_quota > 0));

  const requestSettlement = async (apply) => {
    if (loading || (apply && !canApply)) return;
    setLoading(true);
    try {
      const response = apply
        ? await API.post('/api/task/settlement/apply', {
            digest: summary.digest,
          })
        : await API.post('/api/task/settlement/preview', {});
      const { success, message, data } = response.data;
      if (
        !success ||
        !data ||
        (!apply &&
          (data.count > 0 || data.charge_count > 0) &&
          (typeof data.digest !== 'string' || !data.digest.trim()))
      ) {
        setSummary(null);
        showError(message || t('请求失败'));
        return;
      }
      setSummary({ ...data, applied: apply });
      if (apply) refresh().catch(showError);
    } catch (error) {
      setSummary(null);
      showError(
        error.response?.data?.message || error.message || t('请求失败'),
      );
    } finally {
      setLoading(false);
    }
  };

  return (
    <>
      <Button
        loading={loading && !summary}
        onClick={() => requestSettlement(false)}
      >
        {t('核算并补退')}
      </Button>
      {summary && (
        <Modal
          visible
          title={summary.applied ? t('补结算结果') : t('补结算预览')}
          maskClosable={false}
          onCancel={() => !loading && setSummary(null)}
          footer={
            <>
              <Button disabled={loading} onClick={() => setSummary(null)}>
                {canApply ? t('取消') : t('关闭')}
              </Button>
              {canApply && (
                <Button
                  theme='solid'
                  loading={loading}
                  onClick={() => requestSettlement(true)}
                >
                  {t('确认补结算')}
                </Button>
              )}
            </>
          }
        >
          <p>
            {t(
              '仅核算全站使用钱包支付的历史 Seedance 任务，不受页面筛选影响。',
            )}
          </p>
          <p className='my-2 font-semibold'>
            {summary.applied
              ? t('实退 {{tasks}} 笔，共 {{quota}} 积分', {
                  tasks: summary.count,
                  quota: summary.quota,
                })
              : t('可退 {{tasks}} 笔，共 {{quota}} 积分', {
                  tasks: summary.count,
                  quota: summary.quota,
                })}{' '}
            · ¥{(summary.quota / 500000).toFixed(6)}
          </p>
          <p className='my-2 font-semibold'>
            {summary.applied
              ? t('已补扣 {{tasks}} 笔，共 {{quota}} 积分', {
                  tasks: summary.charge_count,
                  quota: summary.charge_quota,
                })
              : t('待补扣 {{tasks}} 笔，共 {{quota}} 积分', {
                  tasks: summary.charge_count,
                  quota: summary.charge_quota,
                })}{' '}
            · ¥{(summary.charge_quota / 500000).toFixed(6)}
          </p>
          <Text>{t('跳过 {{skipped}} 笔', { skipped: summary.skipped })}</Text>
          {summary.applied && (
            <Text
              className='ml-4'
              type={summary.failed ? 'danger' : 'secondary'}
            >
              {t('执行失败 {{failed}} 笔', { failed: summary.failed })}
            </Text>
          )}
          {canApply && <p className='mt-2'>{t('确认后先退款，再补扣。')}</p>}
          {summary.insufficient?.length > 0 && (
            <p className='max-h-24 overflow-auto'>
              {t('余额或令牌额度不足的任务编号')}{' '}
              {summary.insufficient.join(', ')}
            </p>
          )}
          {(summary.charge_count > 0 || summary.failed > 0) && (
            <p className='mt-2'>
              {t('余额不足的补扣计入失败，充值后可重新核算并重试。')}
            </p>
          )}
        </Modal>
      )}
    </>
  );
};

const TaskLogsActions = ({ compactMode, setCompactMode, t, refresh }) => {
  return (
    <div className='flex flex-col md:flex-row justify-between items-start md:items-center gap-2 w-full'>
      <div className='flex items-center text-orange-500 mb-2 md:mb-0'>
        <IconEyeOpened className='mr-2' />
        <Text>{t('任务记录')}</Text>
      </div>
      <div className='flex flex-wrap items-center gap-2'>
        {isAdmin() && <TaskSettlement t={t} refresh={refresh} />}
        <CompactModeToggle
          compactMode={compactMode}
          setCompactMode={setCompactMode}
          t={t}
        />
      </div>
    </div>
  );
};

export default TaskLogsActions;
