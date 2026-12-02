#!/usr/bin/env python3
"""在沙箱里把两家的业务流程各走一遍：万邦 建单→查询→删除；顺丰 建单→查询→面单→取消。
    walk.py <token-url> <gateway-base-url> <Host> <gk-state.json> <sf凭证文件(取 api_username)> <日记文件>
请求体照 idp-gateway 仓库两个套件里沙箱接受过的那两份（tests/integration/wanbexpress/run.py 的 parcel_body、
tests/integration/sfintl/run.py 的 order_body）。单号一拿到就写进日记文件；全部清掉之后才删日记。不打印令牌和密钥。"""
import base64, datetime, json, os, secrets, sys, time, urllib.request, urllib.parse, urllib.error
token_url, base, host, state_path, sf_creds, journal = sys.argv[1:7]
c = json.load(open(state_path))['client']
api_username = json.load(open(sf_creds))['api_username']
op = urllib.request.build_opener(urllib.request.ProxyHandler({}))
def token():
    basic = base64.b64encode(f"{c['client_id']}:{c['client_secret']}".encode()).decode()
    with op.open(urllib.request.Request(token_url, data=urllib.parse.urlencode({'grant_type': 'client_credentials', 'audience': 'idp-egress-gateway'}).encode(),
                 headers={'Authorization': 'Basic ' + basic, 'Content-Type': 'application/x-www-form-urlencoded'}), timeout=15) as r: return json.loads(r.read())['access_token']
TOK = token()
def call(method, path, account, body=None):
    h = {'Host': host, 'Authorization': 'Bearer ' + TOK, 'x-provider-account': account}
    data = None
    if body is not None: data = json.dumps(body).encode(); h['Content-Type'] = 'application/json'
    t0 = time.monotonic()
    try:
        with op.open(urllib.request.Request(base + path, data=data, headers=h, method=method), timeout=25) as r: st, raw = r.status, r.read()
    except urllib.error.HTTPError as e: st, raw = e.code, e.read()
    ms = round((time.monotonic() - t0) * 1000)
    try: j = json.loads(raw)
    except ValueError: j = {'_raw': raw[:200].decode(errors='replace')}
    return st, ms, j
def note(entry):
    with open(journal, 'a') as f: f.write(json.dumps(entry) + '\n'); f.flush(); os.fsync(f.fileno())
def say(step, st, ms, shown): print(f'{step:34} HTTP {st} {ms:>5} ms  {shown}', flush=True)
ref = lambda: f"IDPGW-{datetime.datetime.now(datetime.timezone.utc):%Y%m%d}-{secrets.token_hex(6)}"
left = []

# ---- 万邦 ----
W, WA = '/providers/wanbexpress/v1', 'wanb-sandbox'
reference = ref()
body = {'ReferenceId': reference, 'SellingPlatformOrder': None,
        'ShippingAddress': {'Company': 'Company', 'Street1': 'Street1', 'Street2': 'Street1', 'Street3': None, 'City': 'City', 'Province': '',
                            'Country': '', 'CountryCode': 'GB', 'Postcode': 'NW1 6XE', 'Contacter': 'Jon Snow', 'Tel': '134567890', 'Email': '', 'TaxId': ''},
        'WeightInKg': 1.2,
        'ItemDetails': [{'GoodsId': 'GoodsId', 'GoodsTitle': 'GoodsTitle', 'DeclaredNameEn': 'Test', 'DeclaredNameCn': '品名测试',
                         'DeclaredValue': {'Code': 'USD', 'Value': 5.0}, 'ExportDeclaredValue': {'Code': 'USD', 'Value': 10.0},
                         'WeightInKg': 0.6, 'Quantity': 2, 'HSCode': '', 'CaseCode': '',
                         'SalesUrl': 'http://www.amazon.co.uk/gp/product/B00FEDIPQ4', 'IsSensitive': False, 'Brand': '', 'Model': '',
                         'MaterialCn': '', 'MaterialEn': '', 'UsageCn': '', 'UsageEn': '', 'Manufacturer': None, 'ASIN': '',
                         'CertifierId': '', 'ProductId': '', 'VersionId': ''}],
        'TotalValue': {'Code': 'USD', 'Value': 10.0}, 'TotalVolume': {'Length': 1.0, 'Width': 1.0, 'Height': 1.0, 'Unit': 'CM'},
        'WithBatteryType': 'NOBattery', 'Notes': 'Test', 'BatchNo': '', 'WarehouseCode': 'SZ', 'ShippingMethod': '3HPA', 'ItemType': 'SPX',
        'TradeType': 'B2C', 'TrackingNumber': '', 'ImportLabelUrl': '', 'IsMPS': False, 'MPSType': None, 'Cases': [],
        'AllowRemoteArea': True, 'AutoConfirm': False, 'ShipperInfo': None,
        'ProductionOrSalesCompany': {'Name': 'PDD', 'USCC': '91310106575864243X'}}
note({'carrier': 'wanbexpress', 'reference': reference, 'at': 'before create'})
st, ms, j = call('POST', f'{W}/parcels', WA, body)
d = j.get('Data') if isinstance(j.get('Data'), dict) else {}
code = d.get('ProcessCode')
say('万邦 建单', st, ms, {'Succeeded': j.get('Succeeded'), 'ProcessCode': code, 'ReferenceId': d.get('ReferenceId'), 'Status': d.get('Status'), 'Error': j.get('Error')})
if code:
    note({'carrier': 'wanbexpress', 'reference': reference, 'process_code': code})
    st, ms, j = call('GET', f'{W}/parcels/{code}', WA); d = j.get('Data') if isinstance(j.get('Data'), dict) else {}
    say('万邦 查询', st, ms, {'Succeeded': j.get('Succeeded'), 'ProcessCode': d.get('ProcessCode'), 'ReferenceId': d.get('ReferenceId'), 'Status': d.get('Status'), 'fields': len(d)})
    st, ms, j = call('DELETE', f'{W}/parcels/{code}', WA)
    say('万邦 删除', st, ms, {'Succeeded': j.get('Succeeded'), 'Error': j.get('Error')})
    deleted = j.get('Succeeded') is True
    st, ms, j = call('GET', f'{W}/parcels/{code}', WA)
    say('万邦 删除后再查', st, ms, {'Succeeded': j.get('Succeeded'), 'Error': j.get('Error')} if isinstance(j, dict) and 'Succeeded' in j else j)
    if not deleted: left.append(('wanbexpress', code))

# ---- 顺丰国际 ----
F, FA = '/providers/sfintl/v1', 'sf-sandbox'
biz = lambda j: j.get('apiResultData') if isinstance(j.get('apiResultData'), dict) else {}
order = ref()
obody = {'apiUsername': api_username, 'customerOrderNo': order, 'platformOrderId': order, 'platformCode': 'IDPGW',
         'erpCode': '0000', 'erpName': '0000', 'interProductCode': 'INT0255', 'parcelQuantity': 1, 'parcelTotalWeight': 0.31,
         'declaredValue': 1.1, 'declaredCurrency': 'USD', 'isBat': 0, 'createOrderType': '1', 'customsInfo': {},
         'parcelInfoList': [{'amount': 1.1, 'cName': '孕妇上衣', 'currency': 'USD', 'goodsUrl': 'baidu.com', 'hsCode': '620432',
                             'name': 'Maternity Shirt', 'quantity': 1, 'unit': 'piece', 'weight': 0.31}],
         'receiverInfo': {'address': '928 MADISON ST', 'company': 'Kacey Russell', 'contact': 'Kacey Russell', 'country': 'US',
                          'email': 'idpgw-test@example.com', 'phoneNo': '3463079643', 'postCode': '53188-3543', 'regionFirst': 'WI',
                          'regionSecond': 'WAUKESHA', 'regionThird': '', 'telNo': '3463079643'},
         'senderInfo': {'address': 'Zhengxin Industrial 3rd floor,Huating Road 7#,DaLang Street', 'company': '1',
                        'contact': 'tianmeng', 'country': 'CN', 'phoneNo': '17608455622', 'postCode': '518009', 'regionFirst': 'GuangDong',
                        'regionSecond': 'ShenZhen', 'regionThird': 'baoan', 'telNo': '17608455622'}}
note({'carrier': 'sfintl', 'customerOrderNo': order, 'at': 'before create'})
st, ms, j = call('POST', f'{F}/orders', FA, obody)
data = biz(j).get('data') if isinstance(biz(j).get('data'), dict) else {}
waybill = data.get('sfWaybillNo')
say('顺丰 建单', st, ms, {'apiResultCode': j.get('apiResultCode'), 'success': biz(j).get('success'), 'code': biz(j).get('code'), 'msg': biz(j).get('msg'), 'sfWaybillNo': waybill, 'customerOrderNo': data.get('customerOrderNo')} if 'apiResultCode' in j else j)
if waybill:
    note({'carrier': 'sfintl', 'customerOrderNo': order, 'sfWaybillNo': waybill})
    st, ms, j = call('POST', f'{F}/agent-number-queries', FA, {'service': 'WaybillService', 'waybillList': [{'orderNo': order, 'sfWaybillNo': waybill}]})
    b = biz(j); say('顺丰 查询', st, ms, {'apiResultCode': j.get('apiResultCode'), 'success': b.get('success'), 'successData': len(b.get('successData') or []), 'wrongData': len(b.get('wrongData') or [])})
    st, ms, j = call('POST', f'{F}/label-prints', FA, {'apiUsername': api_username, 'printWaybillNoDtoList': [{'sfWaybillNo': waybill}]})
    b = biz(j); pd = b.get('data') if isinstance(b.get('data'), dict) else (b.get('data')[0] if isinstance(b.get('data'), list) and b.get('data') else {})
    url = pd.get('url') if isinstance(pd, dict) else None
    say('顺丰 面单', st, ms, {'apiResultCode': j.get('apiResultCode'), 'success': b.get('success'), 'code': b.get('code'), 'sfWaybillNo': pd.get('sfWaybillNo') if isinstance(pd, dict) else None, 'url': (url[:48] + '…') if isinstance(url, str) else url})
    # 取消：沙箱要么几秒内接受，要么几分钟后才接受（仓库 2026-11-20 的实测）。预算 600 秒，间隔 3/3/6 之后每 10 秒。
    t0, attempt, refusals, others, done = time.monotonic(), 0, 0, 0, False
    while True:
        attempt += 1
        st, ms, j = call('POST', f'{F}/order-cancellations', FA, {'cancelReason': 'IDPGW test order', 'customerOrderNo': order, 'sfWaybillNo': waybill})
        b = biz(j); el = time.monotonic() - t0
        if b.get('success') is True: done = True; break
        if st == 200 and j.get('apiResultCode') == 0 and b.get('success') is False:
            refusals += 1; others = 0; gap = (3, 3, 6)[refusals - 1] if refusals <= 3 else 10
            if refusals in (1, 5) or refusals % 15 == 0: say(f'顺丰 取消（第 {attempt} 次，承运商还不接受）', st, ms, {'code': b.get('code'), 'msg': b.get('msg'), '已过秒': round(el)})
            if el + gap > 600: break
            time.sleep(gap); continue
        others += 1; say(f'顺丰 取消（第 {attempt} 次，非业务应答）', st, ms, {k: j.get(k) for k in list(j)[:4]})
        if others >= 6 or el + 3 > 600: break
        time.sleep(3)
    say(f'顺丰 取消（共 {attempt} 次，{round(time.monotonic() - t0)} 秒）', st, ms, {'apiResultCode': j.get('apiResultCode'), 'success': b.get('success'), 'code': b.get('code'), 'msg': b.get('msg')})
    if not done: left.append(('sfintl', order, waybill))

if left:
    print('\n!! 没有清掉的测试单（日记文件留着）:', left)
    sys.exit(1)
os.remove(journal); print('\n全部清掉了，日记文件已删。')
