/*
Copyright (C) 2023-2026 QuantumNous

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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Spinner } from '@/components/ui/spinner'
import { applyTaskSettlement, previewTaskSettlement } from '../../api'

export function TaskSettlementDialog() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const preview = useMutation({ mutationFn: previewTaskSettlement })
  const apply = useMutation({
    mutationFn: applyTaskSettlement,
    retry: false,
    onSettled: () => {
      preview.reset()
      void queryClient.invalidateQueries({ queryKey: ['logs', 'task'] })
    },
  })
  const estimate = preview.data?.success ? preview.data.data : undefined
  const result = apply.data?.success ? apply.data.data : undefined
  const summary = result ?? estimate
  const canApply =
    estimate?.digest &&
    ((estimate.count > 0 && estimate.quota > 0) ||
      (estimate.charge_count > 0 && estimate.charge_quota > 0))

  return (
    <>
      <Button
        variant='outline'
        disabled={preview.isPending || apply.isPending}
        onClick={() => preview.mutate()}
      >
        {preview.isPending && <Spinner data-icon='inline-start' />}
        {t('Review and settle')}
      </Button>
      <AlertDialog
        open={Boolean(summary)}
        onOpenChange={(open) => {
          if (!open && !apply.isPending) {
            preview.reset()
            apply.reset()
          }
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {result ? t('Settlement results') : t('Settlement preview')}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t(
                'Only past Seedance tasks paid from wallets are included, site-wide and regardless of page filters.'
              )}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {summary && (
            <div
              className='flex flex-col gap-2 text-sm tabular-nums'
              aria-live='polite'
            >
              <p className='font-medium'>
                {t('Refunds: {{tasks}} · {{points}} points', {
                  tasks: summary.count,
                  points: summary.quota,
                })}{' '}
                · ¥{(summary.quota / 500000).toFixed(6)}
              </p>
              <p className='font-medium'>
                {t('Additional charges: {{tasks}} · {{points}} points', {
                  tasks: summary.charge_count,
                  points: summary.charge_quota,
                })}{' '}
                · ¥{(summary.charge_quota / 500000).toFixed(6)}
              </p>
              <p>{t('Skipped: {{skipped}}', { skipped: summary.skipped })}</p>
              {result && (
                <p
                  className={result.failed > 0 ? 'text-destructive' : undefined}
                >
                  {t('Failed: {{failed}}', { failed: result.failed })}
                </p>
              )}
              {result?.insufficient?.length ? (
                <p className='text-destructive max-h-24 overflow-auto'>
                  {t('Insufficient balance · Task IDs')}{' '}
                  {result.insufficient.join(', ')}
                </p>
              ) : null}
              {canApply && (
                <p>{t('Refunds are processed before additional charges.')}</p>
              )}
              {(canApply || (result && result.failed > 0)) && (
                <p className='text-muted-foreground'>
                  {t(
                    'Charges that exceed the wallet balance count as failures. Review again after topping up to retry.'
                  )}
                </p>
              )}
            </div>
          )}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={apply.isPending}>
              {canApply ? t('Cancel') : t('Close')}
            </AlertDialogCancel>
            {canApply && (
              <AlertDialogAction
                disabled={apply.isPending}
                onClick={() => apply.mutate(estimate.digest)}
              >
                {apply.isPending && <Spinner data-icon='inline-start' />}
                {t('Confirm settlement')}
              </AlertDialogAction>
            )}
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
