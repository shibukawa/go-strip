# go-strip

**`go build` の代わりに `go-strip build` を使うと、バイナリが小さくなります。**

[English](README.md)

Go では、パッケージを import しただけで、そのパッケージの初期化が走ります。パッケージ変数が計算され、`init()` が実行され、
それらが触るものはすべてバイナリにリンクされます。空のプログラムに `import _ "net/http"` を 1 行足すだけで、
1.2MB が 3.6MB になります（`-ldflags="-s -w"`）。

go-strip は、プログラムが結果を使わない初期化を見つけ、消しても観測できる違いが出ないことを確かめてから取り除きます。
そのうえで、その初期化だけが必要としていたコードとデータをリンカに捨てさせます。ほかにも、標準のリンカが安全側に倒して
残しているものをいくつか取り除きます（[何を削るか](#何を削るか)）。

```
$ go build       -ldflags="-s -w" -o app .   # 3,600,647 バイト（import _ "net/http"）
$ go-strip build -ldflags="-s -w" -o app .   # 1,806,599 バイト（-49.8%）
```

| プログラム（linux/amd64、`-ldflags="-s -w"`） | `go build` | `go-strip build` |
|---|---:|---:|
| hello world（`fmt.Println`） | 1.51MB | 1.18MB（-21.7%） |
| flag・regexp・text/template を使う CLI | 3.28MB | 2.43MB（-26.0%） |
| `import _ "net/http"` + `print("hello")` | 3.60MB | 1.81MB（-49.8%） |
| net/rpc のサーバとクライアント | 6.06MB | 3.11MB（-48.7%） |
| JSON を返す HTTP サーバとクライアント（net/http の大半を使う） | 7.17MB | 6.97MB（-2.8%） |

上の表のバイナリは、すべて元と同じ動作をします。ELF（Linux）、PE（Windows）、Mach-O（macOS）、WebAssembly
（`js/wasm`、`wasip1/wasm`）に対応しています。検証の方法と結果（標準ライブラリの全パッケージを使った網羅テストを含む）は
[docs/verification.ja.md](docs/verification.ja.md) にまとめています。

## インストール

```
go install github.com/shibukawa/go-strip/cmd/go-strip@latest
```

必要なもの: ソースツリー付きの Go ツールチェーン（`$(go env GOROOT)/src`。公式配布物と `actions/setup-go` には含まれています）。
Go 1.27 で開発・検証しています。初回の実行時に、GOROOT のソースからパッチを当てたリンカをユーザーキャッシュ
（Linux では `~/.cache/go-strip`）に作ります。数秒かかるのは初回だけです。

## 使い方

### `go build` の代わりに

```
go-strip build -o app ./cmd/app
go-strip build -o app -ldflags "-s -w" -trimpath -tags prod ./cmd/app
GOOS=windows GOARCH=amd64 go-strip build -o app.exe ./cmd/app
GOOS=wasip1 GOARCH=wasm go-strip build -o app.wasm ./cmd/app
```

`go build` のフラグ（`-ldflags`、`-tags`、`-trimpath`、`-gcflags` など）はそのまま渡り、`GOOS`、`GOARCH`、`CGO_ENABLED`、
`GOFLAGS` もいつもどおり環境変数から読みます。go-strip 自身が使う `-overlay` と `-toolexec` だけは指定できません。

実行すると、何をしたかを表示します。

```
removed 1353 initializers in 3 rounds
runtime: removed execution tracer, CPU profiler (cannot be enabled by this program)
reflection allowlist: not needed (no reflective method lookup reachable)
size: 5361966 -> 2727702 bytes (-2634264, -49.13%)
```

結果が元より大きくなる場合（ごく小さなプログラムで数バイト大きくなることがあります）は、元のビルドをそのまま出力します。

### オプション

`-fips-inits` 以外はすべて既定で有効です。個別に止めるには `-no-<名前>`（`--no-fmt` でも可）を付けるか、プランファイルで
指定します。優先順位は「コマンドラインで明示したフラグ > プランファイル > 既定値」です。

| オプション | 既定 | 内容 |
|---|---|---|
| （初期化子の削除） | 常に | 使われないパッケージ初期化を取り除く |
| `-no-fmt` / `-fmt` | 自動 | 自分のモジュールの単純な `fmt` 呼び出し（`fmt.Println("x", n)` など）を直接のコードに書き換える。既定では、それで `fmt` がバイナリから丸ごと消えるときだけ。`-fmt` で常に適用 |
| `-no-template` | 有効 | `text/template`・`html/template` のテンプレートがすべてビルド時に分かるとき、テンプレートから呼べるメソッドだけを残させる |
| `-no-reflect` | 有効 | `reflect` の `Method`/`MethodByName` が非定数の引数で呼ばれるとき、全型の exported メソッドではなく、その呼び出しに届きうる型のメソッドだけを残す |
| `-no-runtime` | 有効 | プログラムが有効にできない実行トレーサと CPU プロファイラを runtime から取り除く（`runtime/trace` や `runtime/pprof` を使わない場合） |
| `-fips-inits` | 無効 | FIPS 140 暗号モジュール内の初期化（自己テストの登録）も取り除く。`GODEBUG=fips140=on` で実行しないプログラム向け |
| `-plan ファイル` | | プランファイルに従い、更新する（後述） |
| `-v` | | すべての判断と理由を表示する |
| `-work ディレクトリ` | 一時ディレクトリ | 生成した overlay と途中のビルドを残す |
| `-exclude p1,p2` | | 指定したパッケージに手を触れない（末尾の `/` はその配下すべて） |

`go-strip analyze -v ./cmd/app` で、ビルドせずに判断だけを確認できます。

### 確認とオプトアウト: プランファイル

```
go-strip plan ./cmd/app                               # go-strip.yaml を書き出す
go-strip build -plan go-strip.yaml -o app ./cmd/app
```

`go-strip.yaml` には、go-strip が取り除く初期化子がすべて並び、残したものにはその理由が付きます。項目を止めるには
`action: keep` にします。新しく見つかった項目は `action: remove` で追加され、書き換えた選択は保持されます。ターゲットが
違っても同じファイルにまとめられます。起動時に何かを検証している初期化子（`regexp.MustCompile`、`template.Must`、
直接の `panic`）には `may panic` の警告が付きます。自分のコードでは、宣言の上に `//go-strip:keep` と書いても止められます。

```yaml
initializers:
  - id: 'main: var unusedRE'
    action: remove            # keep にすると残す
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    verified: initialization completed in the original program; the initializer is deterministic
    targets: [linux/amd64]
```

プランファイルをリポジトリに入れておけば、変更を Pull Request でレビューできます。

### テストでの検証: `go-strip test`

```
go-strip test -main ./cmd/app -plan go-strip.yaml ./...
```

テストのある各パッケージについて、`./cmd/app` 向けに決めた削除を適用したテストバイナリを作り、元のテストバイナリと
並べて実行して、go-strip のときだけ落ちるテストを報告します。あわせて次のことを行い、回帰があれば非ゼロで終了します。

* テスト中にリフレクションで引かれた型を記録し、許可リストにない型をプランに追加する
* init 中のシステムコールを比較する（Linux、`strace` が必要）
* 決定的な初期化子の `may panic` 警告を検証済みにする

リフレクションの許可リスト付きでビルドしたプログラムが、消えたメソッドを呼ぶと
`unreachable method called: the method was probably dropped by go-strip's reflection allowlist ...` で止まります。
`go-strip reflect-trace -plan go-strip.yaml ./cmd/app -- <引数>` で実際に引かれる型を記録するか、`-no-reflect` でビルドしてください。

### そのほかのコマンド

```
go-strip inspect app          # init の順序、パッケージ別サイズ、init からしか届かない量の推定（ELF/PE/Mach-O/wasm）
go-strip diff app.orig app    # パッケージ別のサイズ差
go-strip inittrace ./app      # GODEBUG=inittrace=1 の集計（パッケージごとの時間と割り当て）
go-strip patch -disable unicode.init -o app2 app   # 既存のバイナリで特定の init 関数を飛ばす
```

## GitHub Actions への組み込み

go-strip でリリース用バイナリを作る例です。

```yaml
name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        include:
          - { goos: linux,   goarch: amd64 }
          - { goos: darwin,  goarch: arm64 }
          - { goos: windows, goarch: amd64, ext: .exe }
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - name: Cache go-strip's patched linker
        uses: actions/cache@v4
        with:
          path: ~/.cache/go-strip
          key: go-strip-${{ runner.os }}-${{ hashFiles('go.mod') }}
      - run: go install github.com/shibukawa/go-strip/cmd/go-strip@latest
      - name: Build
        env:
          GOOS: ${{ matrix.goos }}
          GOARCH: ${{ matrix.goarch }}
          CGO_ENABLED: '0'
        run: >-
          go-strip build -plan go-strip.yaml
          -o dist/app-${{ matrix.goos }}-${{ matrix.goarch }}${{ matrix.ext }}
          -ldflags "-s -w" -trimpath ./cmd/app
      - uses: actions/upload-artifact@v4
        with:
          name: app-${{ matrix.goos }}-${{ matrix.goarch }}
          path: dist/
```

テストで削除を検証するジョブの例です（Linux ランナー。`strace` を入れると起動時の比較も行います）。

```yaml
  verify:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - run: sudo apt-get update && sudo apt-get install -y strace
      - run: go install github.com/shibukawa/go-strip/cmd/go-strip@latest
      - run: go-strip test -main ./cmd/app -plan go-strip.yaml ./...
```

補足:

* パッチ版リンカはランナーの GOROOT から作ります。キャッシュで省けるのはその数秒だけです。go-strip はキャッシュしたリンカを
  Go のバージョンとソースで識別するので、古いキャッシュが残っていても問題ありません。
* `-plan` を付けると、レビュー済みのプランファイルに従ってビルドします。ただし新しく見つかった削除候補は `action: remove` で
  追加されます。すべての変更をレビューしたい場合は、`git diff --exit-code go-strip.yaml` でジョブを失敗させてください。
* リリースビルドでは、go-strip のバージョンを固定してください（`@latest` ではなく `@vX.Y.Z`）。

## 何を削るか

* **使われないパッケージ初期化。** プログラムが結果を使わず、観測できる副作用もない変数の初期化式と `func init` の中身です。
  消した変数が最終バイナリでまだ参照されていれば、リンカを使った事後検証でその削除を差し戻します。
* **リフレクションによる全メソッド保持。** 非定数の名前で `reflect.Value.MethodByName(name)` を呼ぶ箇所が 1 つでもあると
  （`text/template`、`net/rpc` など）、リンカは interface に入りうる全型の exported メソッドを残します。go-strip は、実際に
  引かれうるものだけを残します。
* **到達できない runtime の機能。** 実行トレーサと CPU プロファイラは、有効にする手段がなくても、スケジューラやシグナル
  ハンドラのフック経由でリンクされたままになっています。
* **`fmt`**: 自分のモジュールでの使い方がすべて直接のコードに置き換えられ、ほかに必要とするものがない場合。

それぞれの判断の仕組みは [docs/design.ja.md](docs/design.ja.md) にまとめています。

## 制約

* module cache にあるサードパーティのモジュールは書き換えません。go コマンドが `GOMODCACHE` 内のファイルの overlay を
  許さないためで、それらの初期化は残ります。vendor したモジュール（`go mod vendor`）は書き換えます。
* runtime、`internal/runtime/*`、cgo で処理されたファイル、FIPS 140 モジュール（`-fips-inits` を付けない場合）には手を触れません。
* panic する初期化子（不正な定数に対する `regexp.MustCompile` など）を消すと、その panic も起きなくなります。そうした項目には
  プランファイルで `may panic` が付き、初期化子が決定的なら `go-strip test` で検証します。
* リフレクションの許可リストは、静的解析と実行時の安全網を組み合わせたものです。詳しくは
  [docs/design.ja.md](docs/design.ja.md#リフレクションの全メソッド保持-reflect) を参照してください。
* 実行時の動作は Linux（ELF）と WebAssembly（Node.js）で確認しています。Windows（PE）と macOS（Mach-O）はサイズのみの確認です。
* Go 1.27.1 で開発・検証しています。go-strip は GOROOT のリンカと、runtime・標準ライブラリのいくつかのファイルに、文字列の
  一致を手がかりにパッチを当てます。一致しない場合はエラーで止まります。

## ライセンス

Apache License 2.0 です。[LICENSE](LICENSE) を参照してください。

go-strip が手元で作るパッチ版リンカは、手元の Go のソースツリーからビルドされます。Go のソースは Go プロジェクトの
BSD 系ライセンスで配布されています。
