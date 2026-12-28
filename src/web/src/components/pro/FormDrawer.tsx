import { Button, Drawer, Form, Space } from "antd";
import { type FormOverlayProps, SyncFields, useReopenReset } from "./FormModal";
/** 侧栏承载较长表单，切换记录时清除旧字段与错误。 */
export function FormDrawer<T extends object>({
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
    <Drawer
      title={title}
      open={open}
      destroyOnHidden
      onClose={onCancel}
      extra={
        <Space>
          <Button onClick={onCancel}>取消</Button>
          <Button
            type="primary"
            loading={confirmLoading}
            onClick={() => form.submit()}
          >
            确定
          </Button>
        </Space>
      }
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
    </Drawer>
  );
}
