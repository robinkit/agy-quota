// 跨语言固定测试向量校验 Orca 插件 device_id 生成与 Go / Magpie 逐字节一致。
import { assert, test } from 'orca/testing'
import { computeDeviceID, computeDeviceIDFromParts } from './device-id'

test('computeDeviceIDFromParts 与 Go / Magpie 跨语言固定测试向量逐字节一致', () => {
  const vectors: Array<[string, string, string, string, string]> = [
    ['MY-PC', 'windows', 'amd64', 'C:\\Users\\Alice', 'e658b4d8bb58e0cf'],
    ['  my-pc  ', 'win32', 'x64', 'c:/users/alice/', 'e658b4d8bb58e0cf'],
    ['MacBook-Pro.local', 'darwin', 'arm64', '/Users/Bob/', '6f92918c1cf9ee23'],
    ['macbook-pro.local', 'darwin', 'arm64', '/users/bob', '6f92918c1cf9ee23'],
    ['DEV-BOX', 'linux', '386', '/home/dev', '53b8ab06f63f58e9'],
    ['dev-box', 'linux', 'ia32', '/home/dev/', '53b8ab06f63f58e9']
  ]

  for (const [host, osName, arch, home, want] of vectors) {
    const got = computeDeviceIDFromParts(host, osName, arch, home)
    assert.match(got, /^[a-f0-9]{16}$/)
    assert.equal(got, want)
  }

  const localId = computeDeviceID()
  assert.match(localId, /^[a-f0-9]{16}$/)
})
