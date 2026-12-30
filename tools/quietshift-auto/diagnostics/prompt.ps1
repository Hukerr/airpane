# Static command. Report data travels as UTF-8 JSON on stdin and is never interpreted.
$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = [Text.UTF8Encoding]::new($false)
$m = [Console]::In.ReadToEnd() | ConvertFrom-Json
Add-Type -AssemblyName PresentationFramework
$view = @'
<Window xmlns="http://schemas.microsoft.com/winfx/2006/xaml/presentation"
        Title="QuietShift · 更新诊断" Width="550" SizeToContent="Height" ResizeMode="NoResize"
        WindowStartupLocation="CenterScreen" Background="#FAFAF9" Foreground="#202D31"
        FontFamily="Microsoft YaHei UI" FontSize="13" UseLayoutRounding="True">
  <Window.Resources>
    <Style TargetType="Button">
      <Setter Property="Padding" Value="13,8"/><Setter Property="Background" Value="White"/>
      <Setter Property="BorderBrush" Value="#D4D9D7"/><Setter Property="Foreground" Value="#273A3C"/>
      <Setter Property="Cursor" Value="Hand"/><Setter Property="Margin" Value="7,0,0,0"/>
      <Setter Property="Template">
        <Setter.Value><ControlTemplate TargetType="Button">
          <Border Name="Shell" Background="{TemplateBinding Background}" BorderBrush="{TemplateBinding BorderBrush}"
                  CornerRadius="6" BorderThickness="1" Padding="{TemplateBinding Padding}">
            <ContentPresenter HorizontalAlignment="Center" VerticalAlignment="Center"/>
          </Border>
          <ControlTemplate.Triggers>
            <Trigger Property="IsMouseOver" Value="True"><Setter TargetName="Shell" Property="Opacity" Value="0.77"/></Trigger>
            <Trigger Property="IsKeyboardFocused" Value="True"><Setter TargetName="Shell" Property="BorderBrush" Value="#118377"/></Trigger>
          </ControlTemplate.Triggers>
        </ControlTemplate></Setter.Value>
      </Setter>
    </Style>
  </Window.Resources>
  <ScrollViewer VerticalScrollBarVisibility="Auto" Background="#FAFAF9">
   <StackPanel Margin="25,23,25,21">
    <StackPanel Orientation="Horizontal">
      <TextBlock Text="QuietShift" FontFamily="Segoe UI" FontWeight="Bold" FontSize="15" Foreground="#08796C"/>
      <TextBlock Text="  /  更新诊断" Foreground="#60736F" VerticalAlignment="Center"/>
    </StackPanel>
    <TextBlock Name="Heading" Margin="0,12,0,9" FontSize="21" FontWeight="SemiBold" TextWrapping="Wrap"/>
    <TextBlock Name="Advice" TextWrapping="Wrap" Foreground="#526568" LineHeight="21"/>
    <StackPanel Name="Report" Margin="0,16,0,0">
      <Border Background="White" BorderBrush="#DCE1DF" BorderThickness="1" CornerRadius="9" Padding="15,12">
        <StackPanel>
          <TextBlock Name="Repo" FontFamily="Segoe UI" FontWeight="SemiBold" Foreground="#08796C"/>
          <TextBlock Name="Summary" TextWrapping="Wrap" FontWeight="SemiBold" Margin="0,8,0,7"/>
          <TextBlock Name="Body" TextWrapping="Wrap" LineHeight="22" Foreground="#354A4E"/>
        </StackPanel>
      </Border>
      <TextBlock Name="Notice" Margin="0,12,0,0" LineHeight="20" Foreground="#735225" TextWrapping="Wrap"/>
    </StackPanel>
    <TextBlock Name="Storage" Margin="0,9,0,0" FontSize="12" Foreground="#627675" TextWrapping="Wrap"/>
    <StackPanel Orientation="Horizontal" HorizontalAlignment="Right" Margin="0,19,0,0">
      <Button Name="Cancel" IsCancel="True" IsDefault="True" Content="仅保留本地"/>
      <Button Name="Web" Content="在网页填写"/>
      <Button Name="Send" Foreground="White" Background="#08796C" BorderBrush="#08796C" Content="发送本次报告"/>
    </StackPanel>
   </StackPanel>
  </ScrollViewer>
</Window>
'@
$w = [Windows.Markup.XamlReader]::Parse($view)
$w.MaxHeight = [Math]::Max(200, [Windows.SystemParameters]::WorkArea.Height - 30)
foreach ($name in 'Heading','Advice','Report','Repo','Summary','Body','Notice','Storage','Send','Cancel','Web') {
    Set-Variable -Name $name -Value $w.FindName($name)
}
$w.Tag = 'local'
$Advice.Text = $m.advice
$Storage.Text = '日志目录不可写，本次记录未保存。'
if ($m.file) {
    $Storage.Text = '本地日志已保存  ·  点击查看'
    $Storage.ToolTip = $m.file
    $Storage.Foreground = '#08796C'
    $Storage.Cursor = 'Hand'
    $Storage.Add_MouseLeftButtonUp({
        try { Start-Process -FilePath "$env:SystemRoot\System32\notepad.exe" -ArgumentList ('"' + $m.file + '"') }
        catch { $Storage.Text = $m.file }
    })
} else { $Cancel.Content = '不发送' }
if ($m.demo) { $Storage.Text = '演示数据  ·  不会发出任何报告'; $Cancel.Content = '仅保留本地' }
if ($m.mode -eq 'ask') {
    $Heading.Text = '遇到问题，是否发送到 GitHub？'
    $Repo.Text = $m.repo + '   /   Issues'
    $Summary.Text = $m.title
    $Body.Text = $m.body.Replace([string][char]10 + [char]10,[string][char]10)
    $Notice.Text = '以上内容将以你的 GitHub 账号公开发布。不附带完整日志。'
    if ($m.direct) {
        $Notice.Text += '直接发送使用本机 gh 已登录的账号。'
        $Send.Add_Click({ $w.Tag = 'send'; $w.Close() })
    } else {
        $Send.Visibility = 'Collapsed'
        $Web.Content = '前往 GitHub 提交'
        $Notice.Text += '浏览器会预填内容，需要你在网页确认提交。'
    }
    if ($m.demo) { $Notice.Text = '真实报错时，上方内容在你选择发送后会公开到 GitHub。完整日志留在本机。' }
    $Web.Add_Click({ $w.Tag = 'web'; $w.Close() })
} else {
    $Report.Visibility = 'Collapsed'
    $Web.Visibility = 'Collapsed'
    $Cancel.Content = '关闭'
    if ($m.mode -eq 'sent') {
        $Heading.Text = '已创建 GitHub Issue'
        $Send.Content = '查看 Issue'
        $Send.Add_Click({ $w.Tag = 'visit'; $w.Close() })
    } else {
        $Heading.Text = '未确认发送成功'
        $Send.Visibility = 'Collapsed'
    }
}
$Cancel.Add_Click({$w.Close()})
$w.Add_ContentRendered({[void]$Cancel.Focus()})
[void]$w.ShowDialog()
[Console]::WriteLine($w.Tag)
