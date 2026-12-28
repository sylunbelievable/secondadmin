import { Form, type FormInstance, Modal } from "antd";
import { type ReactNode, useEffect, useRef } from "react";
/** 弹层表单通过记录键区分编辑目标，关闭后丢弃草稿。 */
export type FormOverlayProps<T extends object> = {
  title: string;
  open: boolean;
  confirmLoading?: boolean;
  initialValues?: Partial<T>;
  recordKey?: string | number;
  form?: FormInstance<T>;
  onCancel: () => void;
  onFinish: (values: T) => void;
  children: ReactNode;
};
/** 用于短表单的模态框，重新打开时按初始值重建。 */
export function FormModal<T extends object>({
  title,
  open,
  confirmLoading,
  initialValues,
  recordKey,
  form: external,
  onCancel,
  onFinish,
  children,
}: FormOverlayProps<T>) {
  const [form] = Form.useForm<T>(external);
  useReopenReset(form, open);
  return (
    <Modal
      title={title}
      open={open}
      destroyOnHidden
      confirmLoading={confirmLoading}
      onCancel={onCancel}
      onOk={() => form.submit()}
    >
      <Form
        key={recordKey}
        clearOnDestroy
        form={form}
        initialValues={initialValues}
        layout="vertical"
        onFinish={onFinish}
        disabled={confirmLoading}
      >
        <SyncFields initialValues={initialValues} recordKey={recordKey} />
        {children}
      </Form>
    </Modal>
  );
}

/** 弹层未完成卸载动画即从关闭切回打开时（Portal 仍在挂载），主动重置表单以丢弃未保存草稿。 */
export function useReopenReset<T extends object>(
  form: FormInstance<T>,
  open: boolean,
) {
  const prevOpen = useRef(open);
  useEffect(() => {
    if (open && !prevOpen.current) {
      form.resetFields();
    }
    prevOpen.current = open;
  }, [form, open]);
}

/**
 * 位于 Form Portal 内部同步初始值：
 * 1. 首次挂载及 React 19 StrictMode 重挂载时回填 initialValues（避免 clearOnDestroy 清空表单后不回显）；
 * 2. 异步详情到达或切换编辑目标（initialValues / recordKey 变化）时重置字段；
 * 3. 同一记录打开期间若引用不变，保留用户已填写的草稿。
 */
export function SyncFields({
  initialValues,
  recordKey,
}: {
  initialValues?: object;
  recordKey?: string | number;
}) {
  const form = Form.useFormInstance();
  const mounted = useRef(false);
  const previous = useRef<{ values?: object; key?: string | number }>({
    values: initialValues,
    key: recordKey,
  });
  useEffect(() => {
    if (
      !mounted.current ||
      previous.current.values !== initialValues ||
      previous.current.key !== recordKey
    ) {
      mounted.current = true;
      previous.current = { values: initialValues, key: recordKey };
      form.resetFields();
    }
    return () => {
      // StrictMode 模拟卸载或 Portal 隐藏卸载时复位标记，确保下次挂载重新回显 initialValues
      mounted.current = false;
    };
  }, [form, initialValues, recordKey]);
  return null;
}
