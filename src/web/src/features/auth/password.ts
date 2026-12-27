import { z } from "zod";
import { zodRule } from "@/lib/zodRule";
/** 与服务端的字符数和字节上限一致。 */
export const passwordRule = zodRule(
  z
    .string()
    .refine(
      (v) =>
        Array.from(v).length >= 8 && new TextEncoder().encode(v).length <= 72,
      "密码至少 8 个字符，最多 72 字节",
    ),
);
