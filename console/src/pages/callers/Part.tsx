// 几个，占它自己的请求多少。出错的比例过了「需要处理」的那两档（样本够时）就上色加粗。调用方页和接口页共用。
import { errorLevel } from "../../wording";
import { n0, share } from "../overview/traffic";

export function Part({ n, of, errors }: { n: number; of: number; errors?: boolean }) {
  const level = errors ? errorLevel(of, n / Math.max(1, of)) : "";
  return <><span className={level ? `n-err n-err-${level}` : undefined}>{share(n, of)}</span><span className="cell-sub">{n0(n)} 个</span></>;
}
