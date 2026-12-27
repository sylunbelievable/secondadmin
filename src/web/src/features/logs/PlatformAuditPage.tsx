import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { Button } from "antd";
import { useState } from "react";
import { auditPlatform, type PlatformLog } from "@/api/generated";
import { DataTableCard } from "@/components/pro/DataTableCard";
import { AuditDetail } from "./AuditDetail";
import { decimalId, Filters, pageProps, sdkId, TextFilter } from "./ops";

const route = getRouteApi("/_app/platform/audit");
/** 按操作与目标租户追溯平台行为。 */
export function PlatformAuditPage() {
  const search = route.useSearch(),
    navigate = route.useNavigate();
  const [id, setId] = useState<string>();
  const list = useQuery({
    queryKey: ["audit", "platform", search],
    queryFn: async ({ signal }) =>
      (
        await auditPlatform({
          signal,
          query: {
            ...search,
            targetTenantId: search.targetTenantId
              ? sdkId(search.targetTenantId)
              : undefined,
          },
          throwOnError: true,
        })
      ).data.data,
  });
  return (
    <>
      <DataTableCard<PlatformLog>
        title="平台审计"
        search={search}
        {...pageProps(list)}
        onSearchChange={(next) => navigate({ search: { ...search, ...next } })}
        toolbar={
          <Filters
            search={search}
            submit={(v) => navigate({ search: { ...search, ...v, page: 1 } })}
          >
            <TextFilter name="action" label="操作" />
            <TextFilter
              name="targetTenantId"
              label="目标租户 ID"
              schema={decimalId.optional()}
            />
          </Filters>
        }
        columns={[
          { title: "时间", dataIndex: "createdAt" },
          { title: "操作", dataIndex: "action" },
          { title: "操作人 ID", dataIndex: "actorId" },
          { title: "目标租户", dataIndex: "targetTenantId" },
          { title: "原因", dataIndex: "reason" },
          { title: "请求 ID", dataIndex: "requestId" },
          {
            title: "详情",
            render: (_, row) => (
              <Button type="link" onClick={() => setId(row.id)}>
                查看
              </Button>
            ),
          },
        ]}
      />
      <AuditDetail
        row={list.data?.items.find((x) => x.id === id)}
        close={() => setId(undefined)}
      />
    </>
  );
}
