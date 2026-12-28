import { Button, Drawer, Form, Space } from "antd";
import { type FormOverlayProps, SyncFields, useReopenReset } from "./FormModal";
/** 侧栏承载中长表单（≥ 6 字段、含多行文本/JSON 或分组），切换记录时清除旧字段与错误。 */
export function FormDrawer<T extends object>({
  title,
  open,
  confirmLoading,
  initialValues,
  recordKey,
  form: external,
  size = 520,
  onCancel,
  onFinish,
  children,
}: FormOverlayProps<T> & { size?: number | "default" | "large" }) {
  const [form] = Form.useForm<T>(external);
  useReopenReset(form, open);
  return (
    <Drawer
      title={title}
      open={open}
      size={size}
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
