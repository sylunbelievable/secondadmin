import { Button, Drawer, Flex, Form } from "antd";
import { type FormOverlayProps, SyncFields, useReopenReset } from "./FormModal";
/** 侧栏承载中长表单（≥ 6 字段、含多行文本/JSON 或分组），顶栏展示标题、中间表单区自适应视口滚动、底栏固定操作按钮。 */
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
      styles={{
        body: {
          flex: 1,
          minHeight: 0,
          overflowY: "auto",
        },
      }}
      footer={
        <Flex justify="flex-end" gap="small">
          <Button onClick={onCancel}>取消</Button>
          <Button
            type="primary"
            loading={confirmLoading}
            onClick={() => form.submit()}
          >
            确定
          </Button>
        </Flex>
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
