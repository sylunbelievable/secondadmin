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
        <SyncFields initialValues={initialValues} />
        {children}
      </Form>
    </Modal>
  );
}

/** 初始数据异步到达或切换时按当前表单初始值重置，保留未变记录的草稿。 */
export function SyncFields({ initialValues }: { initialValues?: object }) {
  const form = Form.useFormInstance();
  const previous = useRef(initialValues);
  useEffect(() => {
    if (previous.current === initialValues) return;
    previous.current = initialValues;
    form.resetFields();
  }, [form, initialValues]);
  return null;
}
